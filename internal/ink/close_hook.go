//go:build linux || darwin

package ink

import (
	"context"
	"fmt"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
)

type CloseHook ApprovalHook

func (h *CloseHook) Validate() error {
	return validateCommandHook("post_close", (*ApprovalHook)(h))
}

type CloseEvent struct {
	ID         string           `json:"event_id"`
	Event      string           `json:"event"`
	State      string           `json:"state"`
	Repository string           `json:"repository"`
	PullNumber int              `json:"pull_number"`
	PullURL    string           `json:"pull_url"`
	SHA        string           `json:"sha"`
	MergeSHA   string           `json:"merge_sha,omitempty"`
	Origin     *execution.Route `json:"origin,omitempty"`
	Developer  *Assignee        `json:"developer,omitempty"`
}

type CloseHookRun struct {
	Payload        CloseEvent `json:"payload"`
	Hook           *CloseHook `json:"hook"`
	ConfigRevision int64      `json:"config_revision"`
	State          string     `json:"state"`
	StartedAt      time.Time  `json:"started_at,omitempty"`
	FinishedAt     time.Time  `json:"finished_at,omitempty"`
	Error          string     `json:"error,omitempty"`
}

// Persist the event and any merge notice together. The work version at the
// transition distinguishes a new close after a reopen, even at the same SHA.
func (s *Service) recordObservedClose(w *Work, previous Pull, cfg EffectiveConfig) {
	w.settleInterruptedMergeNotices(s.now())
	hook := cfg.Repository.PostClose
	pull := w.Pull
	if hook == nil || pull.State != "closed" || !validSHA(pull.Head.SHA) ||
		(previous.State == "closed" && previous.Merged == pull.Merged && previous.Head.SHA == pull.Head.SHA) {
		return
	}
	event := CloseEvent{
		ID:    fmt.Sprintf("%s:%s:pr_closed:%d", keyForWork(w), pull.Head.SHA, w.Version),
		Event: "pr_closed", State: w.Phase, Repository: w.Repo, PullNumber: pull.Number,
		PullURL: pull.URL, SHA: pull.Head.SHA, Origin: cloneRoute(w.Origin),
	}
	if w.Developer != (Assignee{}) {
		event.Developer = cloneAssignee(w.Developer)
	}
	if pull.Merged {
		event.MergeSHA = pull.MergeCommitSHA
		run := AutoMergeRun{State: "merged", SHA: event.SHA}
		for _, prior := range w.AutoMerges {
			if prior.SHA == event.SHA {
				run.Reviewer, run.ReviewID = prior.Reviewer, prior.ReviewID
				break
			}
		}
		s.reserveMergedNotification(w, cfg.Repository, run)
	}
	w.CloseHooks = append(w.CloseHooks, CloseHookRun{Payload: event, Hook: hook, ConfigRevision: cfg.Revision, State: "pending"})
}

func (w *Work) readyCloseHook() *CloseHookRun {
	for i := range w.CloseHooks {
		run := &w.CloseHooks[i]
		if run.State == "pending" && (run.Payload.State == "closed" || w.mergeNoticeSettled(run.Payload.SHA)) {
			return run
		}
	}
	return nil
}

func (w *Work) mergeNoticeSettled(sha string) bool {
	for _, n := range w.Notifications {
		if n.Event == "pr_merged" && n.SHA == sha {
			switch n.State {
			case "acknowledged", "sent", "accepted", "failed", "unsupported", "superseded", "manual":
				return true
			default:
				return false
			}
		}
	}
	return true
}

func (s *Service) beginCloseHook(ctx context.Context, id string) (*CloseHookRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := s.store.loadWork(id)
	if err != nil || w == nil {
		return nil, err
	}
	run := w.readyCloseHook()
	if run == nil {
		return nil, nil
	}
	// The command may have changed external state before a daemon crash.
	run.State, run.StartedAt = "unknown", s.now()
	return run, s.store.saveWork(w)
}

func (s *Service) runCloseHooks(ctx context.Context, id string) error {
	for {
		run, err := s.beginCloseHook(ctx, id)
		if err != nil || run == nil {
			return err
		}
		runErr, diagnostic := executeCommandHook(ctx, (*ApprovalHook)(run.Hook), run.Payload)
		state := "succeeded"
		if runErr != nil {
			state = "failed"
			s.warnError("execute post_close hook", runErr, "repo", run.Payload.Repository, "number", run.Payload.PullNumber)
		}
		if err := s.finishCloseHook(id, run.Payload.ID, state, diagnostic); err != nil {
			return err
		}
	}
}

func (s *Service) finishCloseHook(id, eventID, state, diagnostic string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.store.loadWork(id)
	if err != nil || w == nil {
		return err
	}
	for i := range w.CloseHooks {
		run := &w.CloseHooks[i]
		if run.Payload.ID == eventID && run.State == "unknown" {
			run.State, run.Error, run.FinishedAt = state, diagnostic, s.now()
			return s.store.saveWork(w)
		}
	}
	return nil
}
