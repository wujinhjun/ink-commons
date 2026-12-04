package httpagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

func TestAuthenticatedStatusAndStop(t *testing.T) {
	operations := []string{}
	d := execution.Delivery{TaskID: "task", AttemptID: "attempt", Attempt: 2}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer executor-secret" {
			t.Error("missing authenticated source")
		}
		var req struct {
			Operation string             `json:"operation"`
			Task      execution.Delivery `json:"task"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		if req.Task.TaskID != d.TaskID || req.Task.AttemptID != d.AttemptID || req.Task.Attempt != 2 {
			t.Error("missing execution round")
		}
		operations = append(operations, req.Operation)
		json.NewEncoder(w).Encode(map[string]any{"receipt": execution.Receipt{TaskID: d.TaskID, AttemptID: d.AttemptID, Sequence: 4, State: "stopped"}})
	}))
	defer server.Close()
	e, err := New(server.Client(), server.URL, "executor-secret", []string{"deliver", "status", "stop"}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"status", "stop"} {
		var r execution.Receipt
		if operation == "status" {
			r, err = e.Status(context.Background(), execution.Route{}, d)
		} else {
			r, err = e.Stop(context.Background(), execution.Route{}, d)
		}
		if err != nil || r.AttemptID != d.AttemptID || r.Sequence != 4 {
			t.Fatal(r, err)
		}
	}
	if len(operations) != 2 || operations[0] != "status" || operations[1] != "stop" {
		t.Fatal(operations)
	}
}

func TestLegacyEndpointReceivesNoMonitoringRequests(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("legacy endpoint received execution operation") }))
	defer server.Close()
	e, err := New(server.Client(), server.URL, "", []string{"prepare", "deliver"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Status(context.Background(), execution.Route{}, execution.Delivery{}); err == nil {
		t.Fatal("legacy monitoring was enabled")
	}
	if _, err = e.Stop(context.Background(), execution.Route{}, execution.Delivery{}); err == nil {
		t.Fatal("legacy stop was enabled")
	}
}

func TestAdapterRejectsRedirectsAndRedactsResponseBody(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("adapter followed a redirect")
	}))
	defer destination.Close()
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusBadGateway} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", destination.URL)
			http.Error(w, "secret-token /private/agent/state", status)
		}))
		executor, err := New(server.Client(), server.URL, "secret-token", []string{"deliver"}, false, false)
		if err != nil {
			t.Fatal(err)
		}
		err = executor.Deliver(context.Background(), execution.Route{}, execution.Delivery{})
		server.Close()
		var got execution.HTTPStatusError
		if !errors.As(err, &got) || int(got) != status || strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "/private/") {
			t.Fatalf("expected redacted HTTP status %d, got %v", status, err)
		}
	}
}

func TestExecutorSendsProtocolGuidance(t *testing.T) {
	route := execution.Route{Provider: "host", Target: "reviewer", Session: "session-42"}
	task := execution.Delivery{TaskID: "task-42", Repository: "acme/project", Number: 42, SHA: "abc",
		Role: "reviewer", AttemptID: "attempt-42", Attempt: 1, ContextBefore: "2026-12-04T00:00:00Z"}
	n := execution.Notification{EventID: "event-42", Event: "pr_merged", Repository: task.Repository, Number: task.Number, SHA: task.SHA}
	requests := make(chan Request, 1)
	server := httptest.NewServer(Handler("", func(_ context.Context, req Request) (Response, error) {
		requests <- req
		return Response{Status: "accepted"}, nil
	}))
	defer server.Close()
	e, err := New(server.Client(), server.URL, "", []string{"deliver", "wake", "notify", "blocked_notice"}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, test := range []struct {
		operation string
		send      func() error
		want      *prompt.Protocol
	}{
		{"deliver", func() error { return e.Deliver(ctx, route, task) }, prompt.Deliver(task)},
		{"wake", func() error { return e.WakeTask(ctx, route, task) }, prompt.WakeTask(route, task)},
		{"notify", func() error { return e.Notify(ctx, route, n, true) }, prompt.Notify(n, true)},
		{"notify", func() error { return e.Notify(ctx, route, n, false) }, prompt.Notify(n, false)},
		{"blocked_notice", func() error { return e.NotifyTaskBlocked(ctx, route, task, "repair needed") }, prompt.BlockedNotice(task, "repair needed")},
	} {
		if err := test.send(); err != nil {
			t.Fatalf("%s: %v", test.operation, err)
		}
		got := <-requests
		if got.Version != 1 || got.Operation != test.operation || got.Route != route || !reflect.DeepEqual(got.Protocol, test.want) {
			t.Fatalf("%s: unexpected request %+v, protocol %+v", test.operation, got, got.Protocol)
		}
	}
}

func TestHandlerProtocolSchema(t *testing.T) {
	const task = `,"task":{"task_id":"task","sha":"abc","repository":"acme/project","pull_number":42,"role":"reviewer"}`
	const notice = `,"notification":{"event_id":"event","event":"pr_merged","sha":"abc","repository":"acme/project","pull_number":42}`
	handler := Handler("", func(context.Context, Request) (Response, error) {
		return Response{Status: "accepted"}, nil
	})
	for _, tc := range []struct {
		name, operation, fields string
		status                  int
	}{
		{"legacy wake", "wake", task, 200},
		{"instructions only", "wake", task + `,"protocol":{"instructions":"claim first"}`, 200},
		{"commands only", "wake", task + `,"protocol":{"commands":{"claim_command":"ink task claim --task task"}}`, 200},
		{"unknown protocol field", "wake", task + `,"protocol":{"prompt":"other"}`, 400},
		{"unknown command field", "wake", task + `,"protocol":{"commands":{"merge_command":"other"}}`, 400},
		{"wrong command type", "wake", task + `,"protocol":{"commands":{"claim_command":[]}}`, 400},
		{"unsupported command for wake", "wake", task + `,"protocol":{"commands":{"ack_command":"other"}}`, 400},
		{"unsupported protocol operation", "prepare", task + `,"protocol":{"instructions":"other"}`, 400},
		{"ack commands without requirement", "notify", notice + `,"require_ack":false,"protocol":{"commands":{"ack_command":"other","status_command":"other"}}`, 400},
		{"ack commands with requirement", "notify", notice + `,"require_ack":true,"protocol":{"commands":{"ack_command":"ink notification ack --event event","status_command":"ink notification status --event event"}}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"version":1,"operation":"` + tc.operation + `","route":{"provider":"host","target":"target","session":"session"}` + tc.fields + `}`
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/execute", strings.NewReader(body)))
			if recorder.Code != tc.status {
				t.Fatalf("got %d %s, want %d", recorder.Code, recorder.Body, tc.status)
			}
		})
	}
}
