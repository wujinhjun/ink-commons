package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/execution/prompt"
)

func taskRequest(operation string) httpagent.Request {
	return httpagent.Request{Version: 1, Operation: operation,
		Route: execution.Route{Provider: "webhook", Target: "agent", Session: "conversation", Parent: "parent"},
		Task:  &execution.Delivery{TaskID: "task-1", Repository: "owner/repo", Number: 42, Role: "reviewer", SHA: "abc"},
	}
}

func execute(t *testing.T, a *Adapter, req httpagent.Request) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/v1/execute", bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer inbound")
	w := httptest.NewRecorder()
	a.Handler("webhook", "inbound").ServeHTTP(w, r)
	return w
}

func newAdapter(t *testing.T, endpoint, template, appendPrompt string) *Adapter {
	t.Helper()
	var templatePath string
	if template != "" {
		templatePath = filepath.Join(t.TempDir(), "prompt.tmpl")
		if err := os.WriteFile(templatePath, []byte(template), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := New(endpoint, "outbound", "", templatePath, appendPrompt)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestPrepare(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("prepare called the webhook")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	a := newAdapter(t, server.URL, "", "")
	for _, tc := range []struct {
		name   string
		change func(*httpagent.Request)
		status int
		body   string
	}{
		{"first", func(*httpagent.Request) {}, 200, "ink-review:owner/repo#42"},
		{"same PR after rework", func(r *httpagent.Request) { r.Task.TaskID, r.Task.SHA = "task-2", "def" }, 200, "ink-review:owner/repo#42"},
		{"different PR", func(r *httpagent.Request) { r.Task.Number++ }, 200, "ink-review:owner/repo#43"},
		{"provider mismatch", func(r *httpagent.Request) { r.Route.Provider = "other" }, 400, ""},
		{"empty target", func(r *httpagent.Request) { r.Route.Target = "" }, 400, ""},
		{"existing session", func(r *httpagent.Request) { r.Route.Session = "existing" }, 400, ""},
		{"developer", func(r *httpagent.Request) { r.Task.Role = "developer" }, 400, ""},
		{"no task", func(r *httpagent.Request) { r.Task = nil }, 400, ""},
		{"empty repo", func(r *httpagent.Request) { r.Task.Repository = " " }, 400, ""},
		{"invalid PR", func(r *httpagent.Request) { r.Task.Number = 0 }, 400, ""},
		{"channel reuse", func(r *httpagent.Request) { r.Task.ReuseDevelopmentThread = true }, 400, ""},
		{"allocation", func(r *httpagent.Request) {
			now := time.Now()
			r.Allocation = &execution.ConversationAllocation{ID: "allocation", Parent: r.Route.Parent, ReservedAt: &now}
			r.Mode = "create"
		}, 400, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := taskRequest("prepare")
			req.Route.Session = ""
			tc.change(&req)
			w := execute(t, a, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", w.Code, tc.status, w.Body)
			}
			if tc.status == 200 {
				var res httpagent.Response
				if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || res.Session != tc.body {
					t.Fatalf("session = %q, want %q; decode: %v", res.Session, tc.body, err)
				}
			}
		})
	}
}

func TestForwarding(t *testing.T) {
	for _, tc := range []struct {
		operation, role, event, instructions string
	}{
		{"wake", "reviewer", "task-wake", "ink task claim"},
		{"deliver", "reviewer", "task-deliver:reviewer", "Review this exact SHA"},
		{"deliver", "developer", "task-deliver:developer", "Read the GitHub review"},
		{"notify", "", "pr_merged", "automatic merge"},
		{"notify", "", "review_approved", "formally approved"},
		{"blocked_notice", "reviewer", "task-blocked", "missing inputs"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			req := taskRequest(tc.operation)
			req.Task.Role = tc.role
			switch tc.operation {
			case "deliver":
				req.Task.Attempt, req.Task.AttemptID = 2, "attempt-2"
			case "notify":
				requireACK := false
				req.Task = nil
				req.Notification = &execution.Notification{EventID: "event", Event: tc.event, Number: 42, Repository: "owner/repo", SHA: "abc"}
				req.RequireACK = &requireACK
			case "blocked_notice":
				req.Reason = tc.instructions
			}
			event := "ink-commons:" + tc.event
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
					r.Header.Get("X-Ink-Event") != event || r.Header.Get("Authorization") != "Bearer outbound" ||
					r.Header.Get("Accept") != "" || r.Header.Get("X-Ink-Signature-256") != "" {
					t.Errorf("unexpected webhook method or headers: %s %v", r.Method, r.Header)
				}
				if key, err := hex.DecodeString(r.Header.Get("X-Ink-Delivery")); err != nil || len(key) != 32 {
					t.Errorf("delivery key is not a SHA-256 digest")
				}
				if _, err := strconv.ParseInt(r.Header.Get("X-Ink-Timestamp"), 10, 64); err != nil {
					t.Errorf("invalid timestamp: %v", err)
				}
				var body payload
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&body); err != nil {
					t.Errorf("decode payload: %v", err)
				}
				if body.Version != 1 || body.Event != event || body.Operation != tc.operation || body.Route != (webhookRoute{"webhook", "agent", "conversation"}) ||
					!strings.Contains(body.Prompt, tc.instructions) ||
					body.Protocol == nil || body.Protocol.Instructions != body.Prompt {
					t.Errorf("unexpected payload: %+v", body)
				}
				if tc.operation == "notify" {
					if body.Task != nil || body.Notification == nil || body.Notification.EventID != "event" || body.RequireACK == nil || *body.RequireACK {
						t.Errorf("unexpected notification fields: %+v", body)
					}
				} else if body.Task == nil || body.Task.TaskID != "task-1" || body.Notification != nil || body.RequireACK != nil {
					t.Errorf("unexpected task fields: %+v", body)
				}
				if tc.operation == "blocked_notice" && (body.Reason == nil || *body.Reason != req.Reason) {
					t.Errorf("unexpected blocked reason: %v", body.Reason)
				}
				if tc.operation != "blocked_notice" && body.Reason != nil {
					t.Error("unexpected reason")
				}
				_, _ = w.Write([]byte(`{"status":"accepted"}`))
			}))
			defer server.Close()
			w := execute(t, newAdapter(t, server.URL, "", ""), req)
			var res httpagent.Response
			if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != 200 || err != nil || res.Status != "accepted" {
				t.Fatalf("unexpected adapter response: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestRejectInvalidDelivery(t *testing.T) {
	a := newAdapter(t, "http://127.0.0.1:1", "", "")
	for _, operation := range []string{"wake", "placement", "deliver"} {
		req := taskRequest(operation)
		req.Route.Session = ""
		switch operation {
		case "placement":
			req.Route.Session = "conversation"
		case "deliver":
			req.Route.Session = "conversation"
			req.Task.Attempt, req.Task.AttemptID = 1, "attempt"
			req.Task.Role = ""
		}
		if w := execute(t, a, req); w.Code != 400 {
			t.Errorf("%s: status %d, want 400", operation, w.Code)
		}
	}
}

func TestPromptRendering(t *testing.T) {
	for _, tc := range []struct {
		name, template, append, want string
	}{
		{"protocol preferred", "", "", "supplied"},
		{"append", "", "custom suffix", "supplied\n\ncustom suffix"},
		{"override", "{{.Event}} {{.Operation}} {{.Route.Parent}} {{.Notification.EventID}} {{.RequireACK}} {{.Reason}} {{.Protocol.Commands.ACKCommand}} {{if .Task}}task{{end}}", "ignored",
			"ink-commons:pr_merged notify parent event true  ack "},
		{"invalid runtime field", "{{.Unknown}}", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := make(chan payload, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body payload
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode payload: %v", err)
				}
				received <- body
				_, _ = w.Write([]byte(`{"id":"receipt"}`))
			}))
			defer upstream.Close()
			req := taskRequest("notify")
			ack := true
			req.RequireACK, req.Task = &ack, nil
			req.Notification = &execution.Notification{EventID: "event", Event: "pr_merged", Number: 42, Repository: "owner/repo", SHA: "abc"}
			req.Protocol = &prompt.Protocol{Instructions: "supplied", Commands: &prompt.Commands{ACKCommand: "ack"}}
			w := execute(t, newAdapter(t, upstream.URL, tc.template, tc.append), req)
			if tc.want == "" {
				if w.Code != 500 || len(received) != 0 {
					t.Fatalf("invalid template: status %d, upstream requests %d", w.Code, len(received))
				}
				return
			}
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			got := <-received
			if got.Prompt != tc.want || got.Protocol == nil || got.Protocol.Instructions != "supplied" {
				t.Errorf("prompt = %q, protocol = %+v", got.Prompt, got.Protocol)
			}
		})
	}
}

func TestTaskFieldsAreTrimmedBeforeRendering(t *testing.T) {
	const cutoff = "2026-12-01T00:00:00Z"
	const template = `{{if or .Task.Source .Task.RequireSameChannel .Task.ReuseDevelopmentThread .Task.ContextBefore}}internal fields{{else}}{{.Task.TaskID}}{{end}} {{.Protocol.Instructions}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Prompt   string                     `json:"prompt"`
			Protocol prompt.Protocol            `json:"protocol"`
			Task     map[string]json.RawMessage `json:"task"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		for _, field := range []string{"source", "require_same_channel", "reuse_development_thread", "context_before"} {
			if _, exists := body.Task[field]; exists {
				t.Errorf("outbound task included %q", field)
			}
		}
		if body.Protocol.Commands != nil || strings.Contains(body.Protocol.Instructions, cutoff) ||
			strings.Contains(body.Protocol.Instructions, "ink context") ||
			!strings.Contains(body.Protocol.Instructions, "Review this exact SHA") ||
			strings.Contains(body.Prompt, "internal fields") || strings.Contains(body.Prompt, cutoff) ||
			strings.Contains(body.Prompt, "ink context") ||
			(body.Prompt != body.Protocol.Instructions && body.Prompt != "task-1 "+body.Protocol.Instructions) ||
			string(body.Task["attempt_id"]) != `"attempt-1"` {
			t.Errorf("unexpected outbound payload: %+v", body)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	req := taskRequest("deliver")
	req.Task.Attempt, req.Task.AttemptID = 1, "attempt-1"
	req.Task.Source = &execution.Route{Provider: "development", Target: "private", Session: "private"}
	req.Task.RequireSameChannel = true
	req.Task.ReuseDevelopmentThread = true
	req.Task.ContextBefore = cutoff
	req.Protocol = prompt.Deliver(*req.Task)
	if !strings.Contains(req.Protocol.Instructions, cutoff) || req.Protocol.Commands.ContextCommand == "" {
		t.Fatal("test delivery must carry prebuilt context guidance")
	}
	for _, promptTemplate := range []string{"", template} {
		if w := execute(t, newAdapter(t, server.URL, promptTemplate, ""), req); w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
	}
}

func TestSignedRetry(t *testing.T) {
	const secret = "test-signing-key"
	type delivery struct {
		key, timestamp, signature string
		body                      []byte
	}
	requests := make(chan delivery, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		requests <- delivery{r.Header.Get("X-Ink-Delivery"), r.Header.Get("X-Ink-Timestamp"), r.Header.Get("X-Ink-Signature-256"), body}
		if r.Header.Get("Authorization") != "Bearer outbound" {
			t.Error("missing bearer token with signed request")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	a, err := New(server.URL, "outbound", secret, "", "")
	if err != nil {
		t.Fatal(err)
	}
	send := func(sec int64) delivery {
		t.Helper()
		a.now = func() time.Time { return time.Unix(sec, 0) }
		if w := execute(t, a, taskRequest("wake")); w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		got := <-requests
		if got.timestamp != strconv.FormatInt(sec, 10) {
			t.Errorf("timestamp = %q, want %d", got.timestamp, sec)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(append([]byte(got.timestamp+"."), got.body...))
		if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); got.signature != want {
			t.Errorf("signature = %q, want %q", got.signature, want)
		}
		return got
	}
	first, retry := send(1765000000), send(1765000001)
	if retry.key != first.key || !bytes.Equal(retry.body, first.body) || retry.signature == first.signature {
		t.Fatalf("unexpected signed retry: first %+v, retry %+v", first, retry)
	}
}

func TestDeliveryKey(t *testing.T) {
	keys := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("X-Ink-Delivery")
		_, _ = w.Write([]byte(`{"id":"receipt"}`))
	}))
	defer server.Close()
	a := newAdapter(t, server.URL, "{{.Protocol.Instructions}}", "")
	req := taskRequest("wake")
	req.Protocol = &prompt.Protocol{Instructions: "constant"}
	send := func() string {
		t.Helper()
		if w := execute(t, a, req); w.Code != 200 {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		return <-keys
	}
	last := send()
	if got := send(); got != last {
		t.Fatalf("retry key = %s, want %s", got, last)
	}
	for _, change := range []func(){
		func() { req.Task.Feedback = "updated structured field" },
		func() { req.Protocol.Instructions = "updated prompt" },
		func() { req.Route.Target = "another agent" },
		func() { req.Route.Session = "another session" },
		func() { req.Task.AttemptID, req.Task.Attempt = "attempt-2", 2 },
		func() { req.Operation = "deliver" },
	} {
		change()
		got := send()
		if got == last {
			t.Fatal("key reused for changed payload")
		}
		last = got
	}
	first, err := deliveryKey("", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := deliveryKey("", nil)
	if _, parseErr := uuid.Parse(first); parseErr != nil || err != nil || first == second {
		t.Fatalf("invalid random keys: %q %q, errors %v %v", first, second, parseErr, err)
	}
}

func TestUpstreamResponses(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status, want int
		body         string
	}{
		{"OK empty", 200, 200, ""},
		{"OK arbitrary", 200, 200, "secret"},
		{"created empty", 201, 200, ""},
		{"created arbitrary", 201, 200, "secret"},
		{"accepted empty", 202, 200, ""},
		{"accepted arbitrary", 202, 200, "secret"},
		{"no content", 204, 200, ""},
		{"other success", 299, 200, "secret"},
		{"large success body", 200, 200, strings.Repeat("secret", 200<<10)},
		{"unauthorized", 401, 502, "secret"},
		{"other client error", 418, 502, "secret"},
		{"bad request", 400, 400, "secret"},
		{"forbidden", 403, 403, "secret"},
		{"not found", 404, 404, "secret"},
		{"conflict", 409, 409, "secret"},
		{"gone", 410, 410, "secret"},
		{"unprocessable entity", 422, 422, "secret"},
		{"rate limited", 429, 429, "secret"},
		{"upstream unavailable", 503, 502, "secret"},
		{"upstream timeout", 504, 504, "secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			w := execute(t, newAdapter(t, server.URL, "", ""), taskRequest("wake"))
			if w.Code != tc.want || strings.Contains(w.Body.String(), "secret") {
				t.Errorf("status = %d, want %d; body %s", w.Code, tc.want, w.Body)
			}
		})
	}
}

func TestTimeout(t *testing.T) {
	for _, flushHeaders := range []bool{false, true} {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if flushHeaders {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
			}
			<-release
		}))
		a := newAdapter(t, server.URL, "", "")
		a.client.Timeout = 60 * time.Millisecond
		w := execute(t, a, taskRequest("wake"))
		close(release)
		server.Close()
		if w.Code != 504 {
			t.Errorf("flush headers %v: status %d, want 504", flushHeaders, w.Code)
		}
	}
}

func TestEndpoints(t *testing.T) {
	for _, tc := range []struct {
		endpoint, token, secret string
		valid                   bool
	}{
		{"", "", "", false},
		{"http://127.0.0.1:8475/hook", "", "", true},
		{"http://localhost/hook", "", "", true},
		{"http://[::1]/hook", "", "", true},
		{"http://127.0.0.2/hook", "", "", true},
		{"http://example.com", "token", "", false},
		{"http://127.0.0.1.example.com", "token", "", false},
		{"https://example.com", "", "", false},
		{"https://127.0.0.1", "", "", false},
		{"https://example.com", "token", "", true},
		{"https://example.com", "", "secret", true},
		{"https://example.com", "token", "secret", true},
		{"https://example.com/?", "", "secret", false},
		{"https://user:pass@example.com", "token", "", false},
		{"https://example.com/?token=secret", "token", "", false},
		{"https://example.com/#fragment", "token", "", false},
		{"ftp://localhost", "token", "", false},
	} {
		if _, err := New(tc.endpoint, tc.token, tc.secret, "", ""); (err == nil) != tc.valid {
			t.Errorf("endpoint %q: got %v, want valid=%v", tc.endpoint, err, tc.valid)
		}
	}
}

func TestRedirectsDisabled(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("followed redirect")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if w := execute(t, newAdapter(t, server.URL, "", ""), taskRequest("wake")); w.Code != 502 {
		t.Fatalf("status %d, want 502", w.Code)
	}
}
