//go:build linux || darwin

package ink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/wujinhjun/ink-commons/internal/execution"
)

const maxAllocationRecoveryAttempts = 6

func (w TaskWake) canRecover() bool {
	return w.Allocation != nil && !w.RecoveryStopped && w.RecoveryAttempts < maxAllocationRecoveryAttempts
}

func retryablePreparationError(err error) bool {
	var status execution.HTTPStatusError
	if errors.As(err, &status) {
		return status == http.StatusTooManyRequests || status >= 500
	}
	var networkErr net.Error
	return errors.As(err, &networkErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// Each pending task is its own durable outbox entry. Wake retries never create
// executor attempts: only claim grants permission to do work.
func (s *Service) dispatchHandoff(ctx context.Context, id string, channelCheck reviewChannelCheck) (bool, error) {
	s.mu.Lock()
	w, err := s.store.loadWork(id)
	if err != nil {
		s.mu.Unlock()
		return false, err
	}
	if !matchesObservation(ctx, w) {
		s.mu.Unlock()
		return true, nil
	}
	if w != nil {
		if err := s.preparePendingConfig(w); err != nil {
			s.mu.Unlock()
			return false, err
		}
	}
	if w == nil || w.Task == nil || w.Task.Handoff == nil {
		s.mu.Unlock()
		return false, nil
	}
	t := w.Task
	h := t.Handoff
	recovering := h.Wake.Preparation == "preparing"
	if h.State != "pending" || h.Wake.Stopped != "" || w.executionBlocked() || s.delivering[id] || s.now().Before(h.Wake.RetryAt) ||
		(recovering && !h.Wake.StatelessPrepare && !h.Wake.canRecover()) {
		s.mu.Unlock()
		return true, nil
	}
	route := h.Assignee.Route
	if route == nil {
		s.mu.Unlock()
		return true, nil
	}
	limit := t.reliability(s.config.Reliability).defaults().MaxAttempts
	if h.Wake.FallbackSource != nil {
		// Leave room for a first wake in the replacement even if the old
		// session was rejected on the final configured attempt.
		limit++
	}
	if !recovering && h.Wake.Attempts >= limit {
		s.stopTaskWake(w, t, "task_wake_exhausted", fmt.Sprintf("task unclaimed after %d wake attempts", h.Wake.Attempts))
		s.refreshWorkflow(w, s.now())
		err := s.store.saveWork(w)
		s.mu.Unlock()
		return true, err
	}
	executor := s.providers[route.Provider]
	if recovering && h.Wake.StatelessPrepare {
		var code, reason string
		switch {
		case !execution.Supports(executor, "prepare_stateless", false):
			code, reason = "task_wake_rejected", "provider no longer declares stateless preparation"
		case h.Wake.PreparationAttempts >= limit:
			code, reason = "task_wake_exhausted", fmt.Sprintf("session preparation exhausted after %d attempts", h.Wake.PreparationAttempts)
		}
		if code != "" {
			s.stopTaskWake(w, t, code, reason)
			s.refreshWorkflow(w, s.now())
			err := s.store.saveWork(w)
			s.mu.Unlock()
			return true, err
		}
	}
	if h.Wake.FallbackSource != nil && route.Session == "" && !supportsWakeReplacement(executor) {
		s.stopTaskWake(w, t, "task_wake_rejected", "provider does not support replacement conversation placement and preparation")
		s.refreshWorkflow(w, s.now())
		err := s.store.saveWork(w)
		s.mu.Unlock()
		return true, err
	}
	waker, ok := executor.(execution.TaskWaker)
	if !execution.Supports(executor, "wake", ok) {
		h.Wake.Error = "provider does not support cooperative task wakes"
		s.refreshWorkflow(w, s.now())
		err = s.store.saveWork(w)
		s.mu.Unlock()
		return true, err
	}
	if err := s.validateReviewPreparation(w); err != nil {
		h.Wake.Error = "review preparation: " + err.Error()
		s.refreshWorkflow(w, s.now())
		saveErr := s.store.saveWork(w)
		s.mu.Unlock()
		return true, saveErr
	}
	if recovering && !h.Wake.StatelessPrepare && !supportsAllocation(executor) {
		h.Wake.Error = "provider cannot recover the reserved conversation"
		err := s.store.saveWork(w)
		s.mu.Unlock()
		return true, err
	}
	if !recovering {
		if current, err := channelCheck.result(s, w); !current || err != nil {
			if err != nil {
				message := "review preparation: " + err.Error()
				if h.Wake.Error != message {
					s.warnError("review placement check failed", err, "repo", w.Repo, "number", w.Pull.Number)
				}
				h.Wake.Error = message
				if retryablePreparationError(err) {
					h.Wake.PreparationAttempts++
					h.Wake.RetryAt = s.now().Add(taskWakeRetryDelay(h.Wake.PreparationAttempts))
					if h.Wake.PreparationAttempts >= limit {
						s.stopTaskWake(w, t, "task_wake_exhausted", message)
					}
				} else if h.Wake.FallbackSource != nil {
					s.stopTaskWake(w, t, "task_wake_rejected", message)
				}
				s.refreshWorkflow(w, s.now())
				err = s.store.saveWork(w)
			}
			s.mu.Unlock()
			return true, err
		}
	}
	if err := execution.ValidateDestination(s.providers, *route, route.Session == ""); err != nil {
		s.mu.Unlock()
		return true, err
	}
	prepared := *route
	wake := h.Wake
	if !recovering {
		if err := reservePreparation(executor, &wake, &prepared, deliveryFor(w, t, "", 0), channelCheck.placement, s.now()); err != nil {
			h.Wake.Error = err.Error()
			if terminalRejection(err) != 0 || h.Wake.FallbackSource != nil {
				s.stopTaskWake(w, t, "task_wake_rejected", h.Wake.Error)
			}
			s.refreshWorkflow(w, s.now())
			err = s.store.saveWork(w)
			s.mu.Unlock()
			return true, err
		}
		wake.StatelessPrepare = wake.Preparation == "preparing" && wake.Allocation == nil &&
			execution.Supports(executor, "prepare_stateless", false)
	}
	if err := s.freezeTaskConfig(w); err != nil {
		s.mu.Unlock()
		return true, err
	}
	if wake.Request == nil {
		d := deliveryFor(w, t, "", 0)
		wake.Request = &d
	}
	h.Wake = wake
	d := *wake.Request
	// Until preparation is saved, claims against a newly resolved route fail.
	needsPreparation := route.Session == ""
	if !needsPreparation {
		h.Assignee.Route = &prepared
		if t.Role == "reviewer" {
			w.Reviewer.Route = &prepared
		}
	}
	if wake.StatelessPrepare && needsPreparation {
		h.Wake.PreparationAttempts++
		h.Wake.RetryAt = s.now().Add(taskWakeRetryDelay(h.Wake.PreparationAttempts))
	} else if recovering {
		h.Wake.RecoveryAttempts++
		h.Wake.RetryAt = s.now().Add(taskWakeRetryDelay(h.Wake.RecoveryAttempts))
	} else if needsPreparation {
		h.Wake.RetryAt = s.now().Add(taskWakeRetryDelay(1))
	}
	if err = s.store.saveWork(w); err != nil {
		s.mu.Unlock()
		return true, err
	}
	s.delivering[id] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.delivering, id); s.mu.Unlock() }()
	if needsPreparation {
		prepareErr := prepareConversation(ctx, executor, &prepared, d, h.Wake.Allocation, recovering)
		s.mu.Lock()
		lw, loadErr := s.store.loadWork(id)
		if loadErr != nil {
			s.mu.Unlock()
			return true, loadErr
		}
		lt := lw.findTask(t.ID)
		if lt == nil || lt.Handoff == nil {
			s.mu.Unlock()
			return true, nil
		}
		lh := lt.Handoff
		if prepareErr != nil {
			if lh.Wake.StatelessPrepare {
				lh.Wake.Error = "session preparation: " + prepareErr.Error()
				if lw.Task == lt && lh.State == "pending" {
					switch {
					case !retryablePreparationError(prepareErr):
						s.stopTaskWake(lw, lt, "task_wake_rejected", lh.Wake.Error)
					case lh.Wake.PreparationAttempts >= limit:
						s.stopTaskWake(lw, lt, "task_wake_exhausted", lh.Wake.Error)
					}
				}
			} else {
				lh.Wake.recordPreparationError(prepareErr, recovering)
				status := terminalRejection(prepareErr)
				if lw.Task == lt && lh.State == "pending" && lh.Wake.FallbackSource != nil && (!recovering && status != 0 ||
					recovering && (status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusGone)) {
					lh.Wake.RecoveryStopped = true
					s.stopTaskWake(lw, lt, "task_wake_rejected", lh.Wake.Error)
				}
			}
			s.warnError("task wake preparation failed", prepareErr, "repo", lw.Repo, "number", lw.Pull.Number)
		} else {
			lh.Wake.Preparation = "prepared"
			lh.Wake.RetryAt = time.Time{}
			lh.Assignee.Route = &prepared
			lh.Wake.Error = ""
			if lw.Task == lt {
				if lt.Role == "reviewer" {
					lw.Reviewer.Route = &prepared
				} else {
					lw.Developer.Route = &prepared
					lw.DeveloperOverride = cloneAssignee(lw.Developer)
				}
			}
		}
		s.refreshWorkflow(lw, s.now())
		err = s.store.saveWork(lw)
		s.mu.Unlock()
		if err != nil || prepareErr != nil {
			return true, err
		}
		if current, err := s.observedHeadCurrent(ctx); err != nil || !current {
			return true, err
		}
	}
	// Reserve the wake only after preparation and the head recheck. A crash
	// during sending still retains the attempt and its retry delay.
	s.mu.Lock()
	current, err := s.store.loadWork(id)
	latest := current.findTask(t.ID)
	eligible := err == nil && matchesObservation(ctx, current) && latest != nil && current.Task == latest && latest.Handoff != nil && latest.Handoff.State == "pending" && !current.executionBlocked()
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && eligible {
		state := &latest.Handoff.Wake
		state.Attempts++
		state.RetryAt = s.now().Add(taskWakeRetryDelay(state.Attempts))
		err = s.store.saveWork(current)
	}
	s.mu.Unlock()
	if err != nil || !eligible {
		return true, err
	}
	sendErr := waker.WakeTask(ctx, prepared, d)
	s.mu.Lock()
	defer s.mu.Unlock()
	current, err = s.store.loadWork(id)
	if err != nil {
		return true, err
	}
	latest = current.findTask(t.ID)
	if latest == nil || latest.Handoff == nil || latest.Handoff.State != "pending" {
		return true, nil
	}
	wakeState := &latest.Handoff.Wake
	wakeState.Error = ""
	status := terminalRejection(sendErr)
	switch {
	case sendErr == nil:
		now := s.now()
		wakeState.AcceptedAt = &now
	case status == 0:
		wakeState.Error = fmt.Sprintf("wake not confirmed; will retry: %v", sendErr)
	case !needsPreparation && latest.Role == "developer" && wakeState.FallbackSource == nil &&
		(status == http.StatusConflict || status == http.StatusGone) && supportsWakeReplacement(executor):
		oldRoute := prepared
		prepared.Session = ""
		latest.Handoff.Assignee.Route = &prepared
		current.UseOriginForReview = true
		// The allocation identity is reserved on the next dispatch after
		// placement resolves the original session's parent.
		*wakeState = TaskWake{Attempts: wakeState.Attempts, FallbackSource: &oldRoute}
	default:
		s.stopTaskWake(current, latest, "task_wake_rejected", fmt.Sprintf("task wake rejected: %v", sendErr))
	}
	s.refreshWorkflow(current, s.now())
	return true, s.store.saveWork(current)
}

func supportsWakeReplacement(provider execution.Executor) bool {
	_, resolves := provider.(execution.PlacementResolver)
	return resolves && supportsAllocation(provider)
}

func (s *Service) stopTaskWake(w *Work, t *Task, code, message string) {
	if t.Handoff.Wake.StatelessPrepare && t.Handoff.Wake.Preparation == "preparing" {
		t.Handoff.Wake.Preparation = ""
	}
	t.Handoff.Wake.Stopped = code
	t.Handoff.Wake.Error = message + "; use ink work assign to bind a working session"
	t.Handoff.Wake.RetryAt = time.Time{}
	s.reserveBlockedNotice(w, t)
}

func (w *TaskWake) recordPreparationError(err error, recovering bool) {
	if recovering {
		w.Error = fmt.Sprintf("find reserved conversation: %v", err)
		if w.AllocationError != "" {
			w.Error = w.AllocationError + "; " + w.Error
		}
		return
	}
	w.Error = "conversation preparation: " + err.Error()
	w.AllocationError = w.Error
}

func supportsAllocation(provider execution.Executor) bool {
	_, allocates := provider.(execution.ConversationAllocator)
	return allocates && execution.Supports(provider, "placement", true) && execution.Supports(provider, "prepare", true)
}

func reservePreparation(provider execution.Executor, state *TaskWake, route *execution.Route, task execution.Delivery, placement *execution.ReviewPlacement, now time.Time) error {
	if placement != nil {
		route.Parent, route.Session = placement.Parent, placement.Session
	}
	if route.Session != "" {
		state.Preparation = "prepared"
		return nil
	}
	if !execution.Supports(provider, "prepare", provider != nil) {
		return fmt.Errorf("execution provider does not support prepare")
	}
	if v, ok := provider.(execution.PreparationValidator); ok {
		if err := v.ValidatePreparation(*route, task); err != nil {
			return err
		}
	}
	if placement != nil {
		if !supportsAllocation(provider) {
			return fmt.Errorf("execution provider does not support allocation recovery")
		}
		stamp := now.UTC()
		state.Allocation = &execution.ConversationAllocation{ID: uuid.NewString(), Parent: route.Parent, ReservedAt: &stamp}
	}
	state.Preparation = "preparing"
	return nil
}

func prepareConversation(ctx context.Context, provider execution.Executor, route *execution.Route, task execution.Delivery, allocation *execution.ConversationAllocation, recovering bool) error {
	if route.Session == "" {
		var err error
		if allocation == nil {
			route.Session, err = provider.Prepare(ctx, *route, task)
		} else {
			mode := "create"
			if recovering {
				mode = "find"
			}
			route.Parent = allocation.Parent
			route.Session, err = provider.(execution.ConversationAllocator).PrepareAllocation(ctx, *route, task, *allocation, mode)
		}
		if err != nil {
			return err
		}
	}
	if !route.Valid(false) {
		return fmt.Errorf("provider returned an invalid destination")
	}
	return provider.Validate(*route, false)
}

// 未领取的任务先保持三次短间隔，再线性退避，避免忙会话持续刷屏。
// 次数由任务持久化，重启不重置；与执行失败重试的 backoff_seconds 独立。
func taskWakeRetryDelay(attempts int) time.Duration {
	if attempts <= 3 {
		return time.Minute
	}
	if attempts >= 62 {
		return time.Hour
	}
	return time.Duration(attempts-2) * time.Minute
}
