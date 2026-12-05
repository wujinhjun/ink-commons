//go:build linux || darwin

package ink

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/execution/webhook"
)

func TestWebhookWakePreparationRetry(t *testing.T) {
	for _, tc := range []struct {
		name, stopped string
		stateless     bool
		failures      []int
		wantPrepares  int
		wantWake      bool
		removeStatus  int
	}{
		{"retry after restart", "", true, []int{503}, 2, true, 0},
		{"exhaustion", "task_wake_exhausted", true, []int{503, 429}, 2, false, 0},
		{"permanent rejection", "task_wake_rejected", true, []int{400}, 1, false, 0},
		{"legacy preparation remains fenced", "", false, []int{503}, 1, false, 0},
		{"superseded stateless preparation allows removal", "", true, []int{503}, 1, false, http.StatusOK},
		{"superseded legacy preparation blocks removal", "", false, []int{503}, 1, false, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHandoffFixture(t)
			if _, err := f.s.changeConfig(f.repo.Repo, "execution.max_attempts", jsonValue(2), false); err != nil {
				t.Fatal(err)
			}
			wakes := make(chan string, 1)
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Version int    `json:"version"`
					Event   string `json:"event"`
					Route   struct {
						Session string `json:"session"`
					} `json:"route"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Version != 1 || payload.Event != "ink-commons:task-wake" {
					t.Errorf("invalid wake payload: %+v, %v", payload, err)
				}
				select {
				case wakes <- payload.Route.Session:
				default:
					t.Error("duplicate wake")
				}
				w.WriteHeader(http.StatusAccepted)
			}))
			defer sink.Close()

			adapter, err := webhook.New(sink.URL, "", "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			handler := adapter.Handler("test", "test-token")
			prepares := 0
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				var req httpagent.Request
				if err := json.Unmarshal(body, &req); err != nil {
					return nil, err
				}
				w := httptest.NewRecorder()
				if req.Operation == "prepare" {
					prepares++
					if req.Allocation != nil || req.Mode != "" || req.Route.Session != "" {
						t.Fatalf("unexpected preparation request: %+v", req)
					}
					if prepares <= len(tc.failures) {
						w.WriteHeader(tc.failures[prepares-1])
						return w.Result(), nil
					}
				}
				handler.ServeHTTP(w, r)
				return w.Result(), nil
			})}
			caps := []string{"prepare", "wake"}
			if tc.stateless {
				caps = append(caps, "prepare_stateless")
			}
			executor, err := httpagent.New(client, "http://127.0.0.1/v1/execute", "test-token", caps, false, false)
			if err != nil {
				t.Fatal(err)
			}
			f.s.providers["test"] = executor
			out := httptest.NewRecorder()
			f.s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/v1/work/acme/project/42/assign",
				strings.NewReader(`{"role":"reviewer","github_login":"reviewer","route":{"provider":"test","target":"new-reviewer"}}`)))
			if out.Code != http.StatusOK {
				t.Fatalf("assign reviewer: %d %s", out.Code, out.Body)
			}
			now := time.Now()
			dispatch := func() TaskWake {
				t.Helper()
				f.s.now = func() time.Time { return now }
				if err := f.s.dispatch(context.Background(), f.repo, f.pull.Number); err != nil {
					t.Fatal(err)
				}
				return f.work(t).Task.Handoff.Wake
			}

			wake := dispatch()
			if prepares != 1 || len(wakes) != 0 || wake.Attempts != 0 {
				t.Fatalf("failed preparation consumed wake budget: %+v", wake)
			}
			if tc.removeStatus != 0 {
				if wake.Preparation != "preparing" || !now.Before(wake.RetryAt) {
					t.Fatalf("expected preparation retry backoff: %+v", wake)
				}
				previous := f.work(t).Task.ID
				f.pull.Head.SHA = strings.Repeat("b", 40)
				f.observe(t)
				work := f.work(t)
				archived := work.findTask(previous)
				if work.Task == nil || work.Task.ID == previous || archived == nil ||
					archived.Handoff == nil || archived.Handoff.State != "superseded" {
					t.Fatalf("new head did not supersede task %s", previous)
				}
				out := lifecycleRequest(t, f.s, http.MethodDelete, "/v1/repositories/"+f.repo.Repo, "", tc.removeStatus)
				if tc.removeStatus == http.StatusConflict && !strings.Contains(out.Body.String(), "unresolved conversation preparation") {
					t.Fatalf("incorrect removal blocker: %s", out.Body)
				}
				return
			}
			if wake.Stopped == "" {
				if wake.RetryAt.IsZero() || wake.Allocation != nil {
					t.Fatalf("expected preparation deadline without an allocation: %+v", wake)
				}
				f.restart(t)
				f.s.providers["test"] = executor
				dispatch()
				if prepares != 1 {
					t.Fatal("preparation retried before its deadline")
				}
				now = wake.RetryAt
				dispatch()
			}
			now = now.Add(2 * time.Minute)
			if !tc.wantWake {
				wake = dispatch()
			} else {
				wake = f.work(t).Task.Handoff.Wake
			}
			if prepares != tc.wantPrepares || wake.Stopped != tc.stopped {
				t.Fatalf("prepares = %d, stop = %q, wake = %+v", prepares, wake.Stopped, wake)
			}
			if tc.wantWake {
				const want = "ink-review:acme/project#42"
				route := f.work(t).Task.Handoff.Assignee.Route
				if route.Session != want || len(wakes) != 1 || <-wakes != want ||
					wake.PreparationAttempts != 2 || wake.Attempts != 1 || wake.AcceptedAt == nil {
					t.Fatalf("prepared route = %+v, wake = %+v", route, wake)
				}
			} else if len(wakes) != 0 || wake.Attempts != 0 {
				t.Fatalf("unprepared task sent a wake: %+v", wake)
			}
		})
	}
}
