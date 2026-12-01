package ccconnect

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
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
