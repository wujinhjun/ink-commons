//go:build linux || darwin

package ink

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/adaptertest"
)

func TestTaskWakeRetryDelay(t *testing.T) {
	for _, tc := range []struct {
		attempts int
		minutes  int
	}{
		{1, 1}, {2, 1}, {3, 1}, {4, 2}, {5, 3}, {6, 4},
		{61, 59}, {62, 60}, {63, 60}, {1000000, 60},
	} {
		if got := taskWakeRetryDelay(tc.attempts); got != time.Duration(tc.minutes)*time.Minute {
			t.Errorf("after wake %d: got %s, want %d minutes", tc.attempts, got, tc.minutes)
		}
	}
}

func TestDiscordAllocationRecoversAfterRestart(t *testing.T) {
	for _, outcome := range []string{"active", "archived", "missing", "ambiguous"} {
		t.Run(outcome, func(t *testing.T) {
			var creates, wakes, archiveReads, sourceReads int
			var title string
			var reservedAt time.Time
			var s *Service
			repo := Repository{
				Repo: "acme/project", TaskMode: "cooperative", ReviewerLogin: "reviewer",
				ReviewerRoute: &execution.Route{Provider: "chat", Target: "reviewer"},
			}
			p := Pull{Number: 42, State: "open", URL: "https://github.com/acme/project/pull/42"}
			p.Head.SHA = strings.Repeat("a", 40)
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				out := httptest.NewRecorder()
				thread := func(id, parent, owner string) map[string]any {
					return map[string]any{
						"id": id, "type": 11, "name": title, "parent_id": parent, "owner_id": owner,
					}
				}
				archivedThread := func(id, owner string, archivedAt time.Time) map[string]any {
					value := thread(id, "77", owner)
					value["thread_metadata"] = map[string]string{"archive_timestamp": archivedAt.Format(time.RFC3339Nano)}
					return value
				}
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v10/channels/77/threads":
					creates++
					var body struct{ Name string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					title = body.Name
					wake := notificationWork(t, s, repo, p).Task.Handoff.Wake
					if wake.Preparation != "preparing" || wake.Allocation == nil || wake.Allocation.ID == "" || !strings.HasPrefix(title, "Review acme/project #42 · ") ||
						wake.Allocation.Parent != "77" || wake.Allocation.ReservedAt == nil || wake.Allocation.ReservedAt.IsZero() {
						t.Fatalf("Discord request was not reserved: %+v", wake)
					}
					reservedAt = *wake.Allocation.ReservedAt
					return nil, context.DeadlineExceeded
				case "GET /api/v10/channels/123":
					sourceReads++
					if sourceReads == 1 {
						return nil, io.EOF
					}
					reply(out, 200, map[string]any{"id": "123", "type": 11, "parent_id": "77", "name": "Development"})
				case "GET /api/v10/channels/77":
					reply(out, 200, map[string]any{"id": "77", "guild_id": "55", "type": 0})
				case "GET /api/v10/users/@me":
					reply(out, 200, map[string]string{"id": "12"})
				case "GET /api/v10/guilds/55/threads/active":
					threads := []map[string]any{thread("111", "88", "12"), thread("222", "77", "15")}
					if outcome == "active" || outcome == "ambiguous" {
						threads = append(threads, thread("999", "77", "12"))
					}
					reply(out, 200, map[string]any{"threads": threads})
				case "GET /api/v10/channels/77/threads/archived/public":
					archiveReads++
					threads := []map[string]any{}
					before := r.URL.Query().Get("before")
					more := false
					older := archivedThread("444", "12", reservedAt.Add(-time.Hour))
					switch outcome {
					case "active":
						if before != "" {
							t.Fatalf("followed archive cursor past allocation window: %s", r.URL)
						}
						threads = append(threads, older)
						more = true
					case "archived":
						firstTimestamp := reservedAt.Add(-time.Minute)
						switch before {
						case "":
							threads = append(threads, archivedThread("333", "15", firstTimestamp))
						case firstTimestamp.Format(time.RFC3339Nano):
							// The candidate remains eligible even with Discord's clock behind the daemon.
							threads = append(threads, archivedThread("999", "12", reservedAt.Add(-4*time.Minute)), older)
						default:
							t.Fatalf("followed archive cursor past allocation window: %s", r.URL)
						}
						more = true
					case "ambiguous":
						threads = append(threads, archivedThread("888", "12", reservedAt))
					}
					reply(out, 200, map[string]any{"threads": threads, "has_more": more})
				case "POST /hook":
					wakes++
					wake := notificationWork(t, s, repo, p).Task.Handoff
					if wake.Wake.Preparation != "prepared" || wake.Assignee.Route.Session != "discord:999" {
						t.Fatalf("wake sent before recovered thread was saved: %+v", wake)
					}
					reply(out, 200, map[string]string{"status": "accepted"})
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL)
				}
				return out.Result(), nil
			})}
			e, err := adaptertest.Discord(t, "chat", client, "http://127.0.0.1:9111/hook", "hook", "discord")
			if err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(t.TempDir(), "state", stateDatabase)
			if err := InitializeState(filepath.Dir(db)); err != nil {
				t.Fatal(err)
			}
			open := func() *Service {
				service, err := NewService(Config{Repositories: []Repository{repo}}, db, map[string]execution.Executor{"chat": e})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { service.Close() })
				return service
			}
			s = open()
			st, err := loadFixture(s.store)
			if err != nil {
				t.Fatal(err)
			}
			id := key(repo.Repo, p.Number)
			st.Work[id] = &Work{
				Repo: repo.Repo, Pull: p, Linked: true,
				Developer: Assignee{Route: &execution.Route{Provider: "chat", Target: "developer", Session: "discord:123"}},
				Reviewer:  Assignee{GitHubLogin: "reviewer", Route: repo.ReviewerRoute},
			}
			st.Work[id].DeveloperOverride = cloneAssignee(st.Work[id].Developer)
			if err := saveFixture(s.store, st); err != nil {
				t.Fatal(err)
			}
			if err := s.observe(repo, p, nil); err != nil {
				t.Fatal(err)
			}
			dispatch := func() {
				t.Helper()
				if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
					t.Fatal(err)
				}
			}
			retry := func() {
				t.Helper()
				st, err := loadFixture(s.store)
				if err != nil {
					t.Fatal(err)
				}
				st.Work[id].Task.Handoff.Wake.RetryAt = time.Time{}
				if err := saveFixture(s.store, st); err != nil {
					t.Fatal(err)
				}
				dispatch()
			}
			dispatch()
			w := notificationWork(t, s, repo, p)
			wake := w.Task.Handoff.Wake
			if creates != 0 || wakes != 0 || wake.Allocation != nil || wake.Preparation != "" ||
				wake.PreparationAttempts != 1 || !strings.Contains(wake.Error, "adapter placement: upstream HTTP 502") {
				t.Fatalf("development lookup should be retryable without reserving a write: %+v", wake)
			}
			dispatch()
			if sourceReads != 1 {
				t.Fatal("development lookup ignored its retry delay")
			}
			retry()
			w = notificationWork(t, s, repo, p)
			if creates != 1 || wakes != 0 || !strings.Contains(w.Task.Handoff.Wake.Error, "adapter prepare: upstream HTTP 504") {
				t.Fatalf("expected ambiguous creation with original error and no wake: %+v", w.Task.Handoff.Wake)
			}
			s.Close()
			s = open()
			retry()
			w = notificationWork(t, s, repo, p)
			h := w.Task.Handoff
			if creates != 1 || h.Wake.RecoveryAttempts != 1 || !strings.Contains(h.Wake.AllocationError, "upstream HTTP 504") {
				t.Fatalf("wrong recovery bookkeeping: %+v, creates=%d", h.Wake, creates)
			}
			if outcome == "missing" || outcome == "ambiguous" {
				for i := 0; i < maxAllocationRecoveryAttempts; i++ {
					retry()
				}
				h = notificationWork(t, s, repo, p).Task.Handoff
				if creates != 1 || wakes != 0 || h.Wake.RecoveryAttempts != maxAllocationRecoveryAttempts || h.Wake.canRecover() ||
					archiveReads != maxAllocationRecoveryAttempts || !strings.Contains(h.Wake.Error, "upstream HTTP 504") {
					t.Fatalf("unresolved allocation should stay fenced: %+v, creates=%d, wakes=%d", h.Wake, creates, wakes)
				}
				return
			}
			wantArchiveReads := 1
			if outcome == "archived" {
				wantArchiveReads = 2
			}
			if archiveReads != wantArchiveReads {
				t.Fatalf("read %d archive pages, want %d", archiveReads, wantArchiveReads)
			}
			if wakes != 1 || h.Wake.Error != "" || h.Wake.AcceptedAt == nil || h.State != "pending" ||
				!strings.Contains(w.Workflow.Reason, "Wake accepted") {
				t.Fatalf("expected an accepted wake and a pending claim: %+v, workflow=%+v", h, w.Workflow)
			}
			(&handoffFixture{s: s}).claim(t, w.Task, strings.Repeat("a", 32), 200)
			w = notificationWork(t, s, repo, p)
			if w.Task.Handoff.State != "claimed" || w.Task.Handoff.ClaimedAt.IsZero() {
				t.Fatalf("expected a durable reviewer claim: %+v", w.Task.Handoff)
			}
		})
	}
}

func TestAdapterPreparationErrorsOnlyPermitReadOnlyRecovery(t *testing.T) {
	for _, tc := range []struct {
		status               execution.HTTPStatusError
		wantReadOnlyRecovery bool
	}{
		{status: http.StatusTooManyRequests, wantReadOnlyRecovery: true},
		{status: http.StatusForbidden, wantReadOnlyRecovery: true},
		{status: http.StatusBadGateway, wantReadOnlyRecovery: true},
	} {
		t.Run(tc.status.Error(), func(t *testing.T) {
			wake := TaskWake{Preparation: "preparing", Allocation: &execution.ConversationAllocation{Parent: "77", Name: "Review"}}
			wake.recordPreparationError(fmt.Errorf("create Discord thread: %w", tc.status), false)
			if wake.Preparation != "preparing" || wake.Allocation == nil ||
				wake.canRecover() != tc.wantReadOnlyRecovery || !strings.Contains(wake.AllocationError, tc.status.Error()) {
				t.Fatalf("incorrect allocation handling: %+v", wake)
			}
		})
	}
}

func TestDeveloperWakeReplacesRejectedSessionThroughAdapter(t *testing.T) {
	for _, tc := range []struct {
		old, replacement int
	}{
		{http.StatusConflict, http.StatusOK},
		{http.StatusGone, http.StatusConflict},
	} {
		t.Run(fmt.Sprintf("%d then %d", tc.old, tc.replacement), func(t *testing.T) {
			f := newHandoffFixture(t)
			var creates int
			var sessions []string
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				out := httptest.NewRecorder()
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v10/channels/456":
					reply(out, 200, map[string]any{"id": "456", "type": 11, "parent_id": "77", "name": "Previous development thread"})
				case "GET /api/v10/channels/77":
					reply(out, 200, map[string]any{"id": "77", "type": 0})
				case "POST /api/v10/channels/77/threads":
					creates++
					var input struct{ Name string }
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						return nil, err
					}
					w := f.work(t)
					wake := w.Task.Handoff.Wake
					if !strings.HasPrefix(input.Name, "Dev acme/project #42 · ") ||
						wake.Allocation == nil || wake.Allocation.Parent != "77" || wake.Preparation != "preparing" {
						t.Errorf("creation lacked a durable Dev reservation: %q %+v", input.Name, wake)
					}
					reply(out, 201, map[string]string{"id": "999"})
				case "POST /hook":
					var input struct {
						Session string `json:"session_key"`
					}
					if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
						return nil, err
					}
					sessions = append(sessions, input.Session)
					if input.Session == "discord:456" {
						out.WriteHeader(tc.old)
					} else {
						w := f.work(t)
						if w.Developer.Route.Session != input.Session || w.Task.Handoff.Assignee.Route.Session != input.Session {
							t.Errorf("replacement not saved before wake: %+v", w.Developer)
						}
						reply(out, tc.replacement, map[string]string{"status": "accepted"})
					}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					out.WriteHeader(http.StatusNotFound)
				}
				return out.Result(), nil
			})}
			executor, err := adaptertest.Discord(t, "chat", client, "http://127.0.0.1:9111/hook", "hook", "discord")
			if err != nil {
				t.Fatal(err)
			}
			f.s.providers["chat"] = executor
			origin := execution.Route{Provider: "chat", Target: "developer", Session: "discord:123"}
			st, err := loadFixture(f.s.store)
			if err != nil {
				t.Fatal(err)
			}
			w := st.Work[key(f.repo.Repo, f.pull.Number)]
			w.Origin = &origin
			w.Developer.Route = &execution.Route{Provider: "chat", Target: "developer", Session: "discord:456"}
			w.DeveloperOverride = cloneAssignee(w.Developer)
			if err := saveFixture(f.s.store, st); err != nil {
				t.Fatal(err)
			}
			review := Review{ID: 42, SHA: f.pull.Head.SHA, State: "CHANGES_REQUESTED"}
			review.User.Login = f.repo.ReviewerLogin
			f.reviews = []Review{review}
			f.observe(t)
			dispatch := func() {
				t.Helper()
				if err := f.s.dispatch(context.Background(), f.repo, f.pull.Number); err != nil {
					t.Fatal(err)
				}
			}
			dispatch()
			w = f.work(t)
			taskID := w.Task.ID
			if creates != 0 || w.Task.Role != "developer" || w.Task.Handoff.Assignee.Route.Session != "" ||
				w.Task.Handoff.Wake.FallbackSource == nil || *w.Origin != origin {
				t.Fatalf("replacement not staged or origin changed: %+v", w)
			}
			f.restart(t)
			f.s.providers["chat"] = executor
			dispatch()
			dispatch()
			w = f.work(t)
			if creates != 1 || strings.Join(sessions, ",") != "discord:456,discord:999" || w.Task.ID != taskID ||
				w.Developer.Route.Session != "discord:999" || w.Developer.Route.Parent != "77" ||
				*w.Origin != origin || *reviewSource(w) != origin {
				t.Fatalf("unexpected replacement: creates=%d sessions=%v developer=%+v", creates, sessions, w.Developer)
			}
			if tc.replacement == http.StatusConflict {
				if w.Task.Handoff.Wake.Stopped != "task_wake_rejected" || !strings.Contains(w.Workflow.Reason, "ink work assign") {
					t.Fatalf("second refusal did not stop wakes: %+v", w.Task.Handoff.Wake)
				}
			} else if w.Task.Handoff.Wake.AcceptedAt == nil {
				t.Fatal("replacement wake was not accepted")
			}
			f.pull.Head.SHA = strings.Repeat("b", 40)
			f.observe(t)
			w = f.work(t)
			if w.Developer.Route.Session != "discord:999" || *deliveryFor(w, w.Task, "", 0).Source != origin {
				t.Fatal("new review lost the replacement route or the original context source")
			}
		})
	}
}

type rejectingWakeExecutor struct {
	wakeExecutor
	err error
}

func (e *rejectingWakeExecutor) WakeTask(ctx context.Context, r execution.Route, d execution.Delivery) error {
	_ = e.wakeExecutor.WakeTask(ctx, r, d)
	return e.err
}

func TestWakeTerminalRejectionStopsAndNotifies(t *testing.T) {
	for _, status := range []execution.HTTPStatusError{400, 403, 404, 409, 410} {
		t.Run(status.Error(), func(t *testing.T) {
			f := newHandoffFixture(t)
			waker := &rejectingWakeExecutor{err: status}
			notifier := &blockedNoticeExecutor{}
			f.s.providers["test"], f.s.providers["chat"] = waker, notifier
			if _, err := f.s.changeConfig(f.repo.Repo, "task_blocked", jsonValue(TaskBlockedHook{
				Route: &execution.Route{Provider: "chat", Target: "alerts", Session: "discord:123"},
			}), false); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := f.s.dispatch(context.Background(), f.repo, f.pull.Number); err != nil {
					t.Fatal(err)
				}
				if err := f.s.reconcileBlockedNotices(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			w := f.work(t)
			if len(waker.wakes) != 1 || w.Task.Handoff.Wake.Stopped != "task_wake_rejected" ||
				w.Task.Handoff.Wake.FallbackSource != nil || len(w.Alerts) != 1 || w.Alerts[0].Code != "task_wake_rejected" ||
				notifier.calls != 1 || !strings.Contains(notifier.reason, "ink work assign") {
				t.Fatalf("expected one rejected wake and one alert notification: %+v %+v", w.Task.Handoff, notifier)
			}
		})
	}
}

func TestWakeUnclaimedRetryLimitSurvivesRestart(t *testing.T) {
	for _, sendErr := range []error{nil, execution.HTTPStatusError(http.StatusTooManyRequests), context.DeadlineExceeded} {
		t.Run(fmt.Sprint(sendErr), func(t *testing.T) {
			f := newHandoffFixture(t)
			waker := &rejectingWakeExecutor{err: sendErr}
			f.s.providers["test"] = waker
			if _, err := f.s.changeConfig(f.repo.Repo, "execution.max_attempts", jsonValue(2), false); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			f.s.now = func() time.Time { return now }
			dispatch := func() {
				t.Helper()
				if err := f.s.dispatch(context.Background(), f.repo, f.pull.Number); err != nil {
					t.Fatal(err)
				}
			}
			dispatch()
			f.restart(t)
			f.s.providers["test"] = waker
			f.s.now = func() time.Time { return now }
			dispatch()
			if len(waker.wakes) != 1 {
				t.Fatal("restart bypassed persisted wake retry delay")
			}
			now = now.Add(time.Minute)
			dispatch()
			if f.work(t).Task.Handoff.Wake.Stopped != "" {
				t.Fatal("final wake should allow a claim window")
			}
			now = now.Add(time.Minute)
			dispatch()
			dispatch()
			w := f.work(t)
			if len(waker.wakes) != 2 || w.Task.Handoff.Wake.Attempts != 2 ||
				w.Task.Handoff.Wake.Stopped != "task_wake_exhausted" || len(w.Alerts) == 0 ||
				w.Alerts[len(w.Alerts)-1].Code != "task_wake_exhausted" || w.Workflow.State != "needs_attention" {
				t.Fatalf("expected exhausted unclaimed wakes: %+v %+v", w.Task.Handoff, w.Alerts)
			}
			f.claim(t, w.Task, claimA, 200)
		})
	}
}

func TestAssignDeveloperWithoutSession(t *testing.T) {
	f := newHandoffFixture(t)
	for _, parent := range []string{"", "77"} {
		route := &execution.Route{Provider: "test", Target: "developer", Parent: parent}
		out := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/v1/work/acme/project/42/assign",
			strings.NewReader(string(jsonValue(workChange{Role: "developer", Route: route})))))
		if out.Code != http.StatusOK || *f.work(t).Developer.Route != *route {
			t.Fatalf("assign unresolved developer got %d: %s", out.Code, out.Body)
		}
	}
}

func TestWakeBudgetStartsAfterPreparedHeadRecheck(t *testing.T) {
	f := newHandoffFixture(t)
	if _, err := f.s.changeConfig(f.repo.Repo, "execution.max_attempts", jsonValue(1), false); err != nil {
		t.Fatal(err)
	}
	body := jsonValue(workChange{
		Role: "reviewer", GitHubLogin: f.repo.ReviewerLogin,
		Route: &execution.Route{Provider: "test", Target: "new-reviewer"},
	})
	out := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/v1/work/acme/project/42/assign", strings.NewReader(string(body))))
	if out.Code != http.StatusOK {
		t.Fatalf("assign without session got %d: %s", out.Code, out.Body)
	}

	w := f.work(t)
	ctx := context.WithValue(context.Background(), observationKey{}, prObservation{
		repo: f.repo.Repo, number: f.pull.Number, head: f.pull.Head.SHA, version: w.Version,
	})
	upstream := f.s.up.http.Transport
	reads := 0
	f.s.up.http.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		reads++
		if reads == 2 {
			out := httptest.NewRecorder()
			out.WriteHeader(http.StatusServiceUnavailable)
			return out.Result(), nil
		}
		return upstream.RoundTrip(r)
	})
	if err := f.s.dispatch(ctx, f.repo, f.pull.Number); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("expected transient head recheck error after preparation, got %v (reads=%d, prepares=%d, wakes=%d)", err, reads, f.executor.prepared, len(f.executor.wakes))
	}
	w = f.work(t)
	wake := w.Task.Handoff.Wake
	if f.executor.prepared != 1 || len(f.executor.wakes) != 0 || wake.Attempts != 0 ||
		wake.Preparation != "prepared" || !wake.RetryAt.IsZero() || w.Task.Handoff.Assignee.Route.Session == "" {
		t.Fatalf("preparation did not persist independently of the wake budget: %+v", wake)
	}

	f.restart(t)
	if err := f.s.dispatch(ctx, f.repo, f.pull.Number); err != nil {
		t.Fatal(err)
	}
	wake = f.work(t).Task.Handoff.Wake
	if f.executor.prepared != 1 || len(f.executor.wakes) != 1 || wake.Attempts != 1 ||
		wake.AcceptedAt == nil || wake.RetryAt.IsZero() || wake.Stopped != "" {
		t.Fatalf("expected the first wake to use the saved session and one attempt: %+v", wake)
	}
}
