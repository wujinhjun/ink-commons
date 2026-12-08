//go:build linux || darwin

package ink

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
)

func installCloseTestHook(t *testing.T, s *Service, repo Repository) string {
	t.Helper()
	dir := t.TempDir()
	script, output := filepath.Join(dir, "hook"), filepath.Join(dir, "events")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat >> \"$1\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.changeConfig(repo.Repo, "post_close", jsonValue(CloseHook{Command: []string{script, output}}), false); err != nil {
		t.Fatal(err)
	}
	return output
}

func readSingleCloseEvent(t *testing.T, path string) CloseEvent {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var event CloseEvent
	if err := json.Unmarshal(data, &event); err != nil {
		t.Fatalf("expected one event: %v", err)
	}
	return event
}

func installCloseTestUpstream(s *Service, pull *Pull) {
	s.up.github = "https://stub.invalid"
	s.up.http = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		out := httptest.NewRecorder()
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			reply(out, 200, []Pull{})
		} else {
			reply(out, 200, *pull)
		}
		return out.Result(), nil
	})}
}

func TestPostCloseMergeWaitsForSameHeadNotification(t *testing.T) {
	for _, tc := range []struct {
		name       string
		requireACK bool
		sendErr    error
		wantState  string
	}{
		{"ACK", true, nil, "acknowledged"},
		{"legacy sent", false, nil, "accepted"},
		{"HTTP 409", true, execution.HTTPStatusError(http.StatusConflict), "failed"},
		{"HTTP 410", true, execution.HTTPStatusError(http.StatusGone), "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &notificationExecutor{requireACK: tc.requireACK, err: tc.sendErr}
			s, repo, p, _, db := notificationFixture(t, e)
			output := installCloseTestHook(t, s, repo)
			installCloseTestUpstream(s, &p)
			p.State, p.Merged, p.MergeCommitSHA = "closed", true, strings.Repeat("b", 40)
			assertNoHook := func() {
				t.Helper()
				if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("hook ran before the merge notification settled: %v", err)
				}
			}
			e.onNotify = func() {
				assertNoHook()
				w := notificationWork(t, s, repo, p)
				if len(w.CloseHooks) != 1 || w.CloseHooks[0].State != "pending" || len(w.Notifications) != 1 ||
					w.Notifications[0].State != "unknown" || w.Notifications[0].SHA != p.Head.SHA {
					t.Fatalf("missing durable merge gate: %+v %+v", w.CloseHooks, w.Notifications)
				}
			}
			s.Poll(context.Background())
			s.hooks.wg.Wait()
			e.onNotify = nil
			if tc.wantState == "acknowledged" {
				assertNoHook()
				w := notificationWork(t, s, repo, p)
				if w.Notifications[0].State != "awaiting_ack" || !pollIncludes(t, s, repo.Repo, p.Number) {
					t.Fatal("HTTP acceptance must keep both receipt and hook pending")
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewService(Config{Repositories: []Repository{repo}}, db, map[string]execution.Executor{"test": e})
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			installCloseTestUpstream(reopened, &p)
			if tc.wantState == "acknowledged" {
				reopened.Poll(context.Background())
				reopened.hooks.wg.Wait()
				assertNoHook()
				receiptFirst(t, reopened, e.notices[0].EventID, true)
			}
			for range 2 {
				reopened.Poll(context.Background())
				reopened.hooks.wg.Wait()
			}
			w := notificationWork(t, reopened, repo, p)
			event := readSingleCloseEvent(t, output)
			if len(e.notices) != 1 || e.prepared != 0 || w.Notifications[0].State != tc.wantState ||
				len(w.CloseHooks) != 1 || w.CloseHooks[0].State != "succeeded" ||
				event.ID != w.CloseHooks[0].Payload.ID || event.Event != "pr_closed" || event.State != "merged" ||
				event.SHA != p.Head.SHA || event.MergeSHA != p.MergeCommitSHA || event.Repository != repo.Repo ||
				event.PullNumber != p.Number || event.PullURL != p.URL || event.Developer == nil || event.Developer.Route.Session != "dev-session" {
				t.Fatalf("unexpected close event or notice: %+v %+v", event, w.Notifications)
			}
			if tc.sendErr != nil && (w.Notifications[0].Error == "" || !w.Notifications[0].RetryAt.IsZero() ||
				len(w.Alerts) != 1 || !w.Alerts[0].Active || w.Alerts[0].Code != "merge_notification_unresolved") {
				t.Fatalf("merge rejection did not settle with alert: %+v %+v", w.Notifications, w.Alerts)
			}
		})
	}
}

func TestPostCloseUnmergedRunsWithoutNotificationAndRestoresPending(t *testing.T) {
	e := &notificationExecutor{requireACK: true}
	s, repo, p, _, db := notificationFixture(t, e)
	output := installCloseTestHook(t, s, repo)
	p.State = "closed"
	if err := s.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	w := notificationWork(t, s, repo, p)
	if len(w.CloseHooks) != 1 || w.CloseHooks[0].State != "pending" || len(w.Notifications) != 0 {
		t.Fatalf("close did not immediately stage the hook: %+v", w.CloseHooks)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewService(Config{Repositories: []Repository{repo}}, db, map[string]execution.Executor{"test": e})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.up.github = "https://stub.invalid"
	reopened.up.http = &http.Client{Transport: testTransport(func(*http.Request) (*http.Response, error) {
		out := httptest.NewRecorder()
		out.WriteHeader(http.StatusServiceUnavailable)
		return out.Result(), nil
	})}
	reopened.Poll(context.Background())
	reopened.hooks.wg.Wait()
	event := readSingleCloseEvent(t, output)
	if event.ID != w.CloseHooks[0].Payload.ID || event.State != "closed" || event.MergeSHA != "" || len(e.notices) != 0 {
		t.Fatalf("unexpected unmerged close payload: %+v", event)
	}
	if pollIncludes(t, reopened, repo.Repo, p.Number) {
		t.Fatal("completed hook kept unmerged closed PR in poll index")
	}

	// A same-head reopen permits a distinct close; an interrupted execution
	// has an unknown outcome and must not be replayed.
	p.State = "open"
	if err := reopened.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	p.State = "closed"
	if err := reopened.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	run, err := reopened.beginCloseHook(context.Background(), key(repo.Repo, p.Number))
	if err != nil || run == nil || run.State != "unknown" || run.Payload.ID == event.ID {
		t.Fatalf("second close was not independently reserved: %+v, %v", run, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	last, err := NewService(Config{Repositories: []Repository{repo}}, db, map[string]execution.Executor{"test": e})
	if err != nil {
		t.Fatal(err)
	}
	defer last.Close()
	installCloseTestUpstream(last, &p)
	last.Poll(context.Background())
	last.hooks.wg.Wait()
	if readSingleCloseEvent(t, output).ID != event.ID {
		t.Fatal("interrupted hook was replayed")
	}
}

func TestPostCloseMergeWithoutNotificationDestination(t *testing.T) {
	s, repo, p, _, _ := notificationFixture(t, &testExecutor{})
	output := installCloseTestHook(t, s, repo)
	w := notificationWork(t, s, repo, p)
	w.Developer.Route = nil
	w.DeveloperOverride = cloneAssignee(w.Developer)
	if err := s.store.saveWork(w); err != nil {
		t.Fatal(err)
	}
	p.State, p.Merged = "closed", true
	installCloseTestUpstream(s, &p)
	s.Poll(context.Background())
	s.hooks.wg.Wait()
	w = notificationWork(t, s, repo, p)
	if len(w.Notifications) != 1 || w.Notifications[0].State != "manual" ||
		readSingleCloseEvent(t, output).State != "merged" {
		t.Fatalf("hook waited despite no notification destination: %+v", w.Notifications)
	}
}

func TestApprovalNotificationTerminalRejection(t *testing.T) {
	for _, status := range []execution.HTTPStatusError{400, 403, 404, 409, 410, 422} {
		t.Run(status.Error(), func(t *testing.T) {
			e := &notificationExecutor{requireACK: true, err: status}
			s, repo, p, review, _ := notificationFixture(t, e)
			if err := s.observe(repo, p, []Review{review}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.notifyApproved(context.Background(), repo, p.Number); err != nil {
					t.Fatal(err)
				}
			}
			w := notificationWork(t, s, repo, p)
			notice := w.Notifications[0]
			if notice.State != "failed" || notice.FinishedAt.IsZero() || !notice.RetryAt.IsZero() ||
				len(e.notices) != 1 || e.prepared != 0 || len(w.Alerts) != 1 || !w.Alerts[0].Active {
				t.Fatalf("approval notification did not settle: %+v %+v", notice, w.Alerts)
			}
		})
	}
}

func TestPostCloseReservedByHandoffVerification(t *testing.T) {
	for _, state := range []string{"closed", "merged"} {
		t.Run(state, func(t *testing.T) {
			f := newHandoffFixture(t)
			output := installCloseTestHook(t, f.s, f.repo)
			task := f.work(t).Task
			f.claim(t, task, claimA, 200)
			f.submit(t, task, claimA, HandoffSubmission{RequestID: "close-race", Handoff: true, ReviewID: 7, Outcome: "APPROVED"}, 200)
			f.pull.State = "closed"
			f.pull.Merged = state == "merged"
			if f.pull.Merged {
				f.pull.MergeCommitSHA = strings.Repeat("d", 40)
			}
			notifier := &notificationExecutor{requireACK: true}
			f.s.providers["test"] = notifier

			f.verify(t)
			w := f.work(t)
			if w.Phase != state || w.findTask(task.ID).Handoff.State != "superseded" ||
				len(w.CloseHooks) != 1 || w.CloseHooks[0].State != "pending" {
				t.Fatalf("verification did not stage closure atomically: phase=%q runs=%+v", w.Phase, w.CloseHooks)
			}
			id := w.CloseHooks[0].Payload.ID
			if f.pull.Merged && (len(w.Notifications) != 1 || w.Notifications[0].Event != "pr_merged" ||
				w.Notifications[0].SHA != f.pull.Head.SHA || w.readyCloseHook() != nil) {
				t.Fatalf("verification omitted merge notice or gate: %+v", w.Notifications)
			}
			f.restart(t)
			f.s.providers["test"] = notifier
			installCloseTestUpstream(f.s, &f.pull)
			f.s.Poll(context.Background())
			f.s.hooks.wg.Wait()
			if f.pull.Merged {
				if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("hook started before merge notice ACK: %v", err)
				}
				if len(notifier.notices) != 1 {
					t.Fatalf("expected one merge notice, got %d", len(notifier.notices))
				}
				receiptFirst(t, f.s, notifier.notices[0].EventID, true)
				f.s.Poll(context.Background())
				f.s.hooks.wg.Wait()
			} else if len(notifier.notices) != 0 {
				t.Fatal("unmerged close delivered a merge notice")
			}
			w = f.work(t)
			event := readSingleCloseEvent(t, output)
			if len(w.CloseHooks) != 1 || w.CloseHooks[0].State != "succeeded" || event.ID != id || event.State != state {
				t.Fatalf("later poll duplicated or lost verification's hook: %+v %+v", w.CloseHooks, event)
			}
		})
	}
}
