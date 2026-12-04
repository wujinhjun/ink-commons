package ccconnect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

func TestAdapterPreservesUpstreamRejections(t *testing.T) {
	for _, status := range []execution.HTTPStatusError{400, 403, 404, 409, 410, 429} {
		t.Run(status.Error(), func(t *testing.T) {
			client := &http.Client{Transport: testTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: int(status), Body: io.NopCloser(strings.NewReader("upstream-private"))}, nil
			})}
			adapter, err := New(client, "http://127.0.0.1:9111/hook", "hook", "")
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(adapter.Handler("chat", "adapter-token"))
			defer server.Close()
			executor, err := httpagent.New(server.Client(), server.URL, "adapter-token", []string{"wake", "notify"}, false, true)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			route := execution.Route{Provider: "chat", Target: "developer", Session: "discord:123"}
			task := execution.Delivery{TaskID: "task", Role: "developer", Repository: "acme/project", Number: 42, SHA: "abc"}
			notice := execution.Notification{EventID: "event", Event: "pr_merged", Repository: task.Repository, Number: task.Number, SHA: "abc"}
			for _, err := range []error{executor.WakeTask(ctx, route, task), executor.Notify(ctx, route, notice, true)} {
				var got execution.HTTPStatusError
				if !errors.As(err, &got) || got != status || strings.Contains(err.Error(), "upstream-private") {
					t.Fatalf("status not preserved or response body exposed: %v", err)
				}
			}
		})
	}
}

func TestAdapterRendersSharedProtocolDefaults(t *testing.T) {
	messages := make(chan string, 1)
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		var payload struct {
			Prompt  string `json:"prompt"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			return nil, err
		}
		messages <- payload.Prompt + payload.Content
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"status":"accepted","id":"99"}`))}, nil
	})}
	adapter, err := New(client, "http://127.0.0.1:9111/hook", "hook", "discord-token")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(adapter.Handler("chat", "adapter-token"))
	defer server.Close()
	executor, err := httpagent.New(server.Client(), server.URL, "adapter-token", []string{"deliver", "wake", "notify", "blocked_notice"}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	route := execution.Route{Provider: "chat", Target: "reviewer", Session: "discord:123"}
	task := execution.Delivery{TaskID: "task", Role: "reviewer", Repository: "acme/project", Number: 42, SHA: "abc", AttemptID: "attempt", Attempt: 1}
	notice := execution.Notification{EventID: "event", Event: "review_approved", Repository: task.Repository, Number: task.Number, SHA: task.SHA}
	reason := strings.Repeat("阻", 651) + " use ink work assign"
	for _, tc := range []struct {
		operation string
		send      func() error
		want      string
	}{
		{"deliver", func() error { return executor.Deliver(ctx, route, task) }, prompt.Deliver(task).Instructions},
		{"wake", func() error { return executor.WakeTask(ctx, route, task) }, prompt.WakeTask(route, task).Instructions},
		{"notify", func() error { return executor.Notify(ctx, route, notice, true) }, prompt.Notify(notice, true).Instructions},
		{"blocked_notice", func() error { return executor.NotifyTaskBlocked(ctx, route, task, reason) }, prompt.BlockedNotice(task, reason).Instructions},
	} {
		if err := tc.send(); err != nil {
			t.Fatalf("%s: %v", tc.operation, err)
		}
		if got := <-messages; got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.operation, got, tc.want)
		}
	}
}
