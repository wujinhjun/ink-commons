//go:build linux || darwin

package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/ink"
)

func TestOperationsUseGlobalFlagsAndExpectedAPI(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ink-ops-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("INK_DATA_DIR", filepath.Join(dir, "unused"))
	t.Setenv("INK_PROVIDER", "environment")
	t.Setenv("INK_TARGET", "env-project")
	t.Setenv("INK_SESSION", "env-session")
	expected := make(chan struct{ method, path, key string }, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := <-expected
		if r.Method != want.method || r.URL.Path != want.path {
			t.Errorf("request %s %s, want %s %s", r.Method, r.URL.Path, want.method, want.path)
		}
		if want.key != "" {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (want.key != "partial environment" && want.key != "agent developer" && body[want.key] == nil) {
				t.Errorf("missing %s in request: %v", want.key, err)
			}
			if want.key == "human" && (string(body["human"]) != "true" || body["route"] != nil || body["github_command"] != nil) {
				t.Errorf("unexpected human assignment: %v", body)
			}
			if want.key == "route" {
				wantRoute := `{"provider":"environment","target":"env-project","session":"env-session"}`
				if r.URL.Path == "/v1/work/acme/project/43/link" {
					wantRoute = `{"provider":"explicit","target":"dev","session":"dev-session"}`
				}
				if strings.HasSuffix(r.URL.Path, "/assign") || strings.HasSuffix(r.URL.Path, "/review") {
					wantRoute = `{"provider":"explicit","target":"review","parent":"review-parent"}`
					if string(body["github_command"]) != `"review-cli"` ||
						(strings.HasSuffix(r.URL.Path, "/assign") && string(body["role"]) != `"reviewer"`) {
						t.Errorf("unexpected reviewer assignment: %v", body)
					}
				}
				if string(body["route"]) != wantRoute || body["human"] != nil {
					t.Errorf("route = %s, want %s with no human flag", body["route"], wantRoute)
				}
			}
			if strings.HasSuffix(r.URL.Path, "/review") {
				if body["role"] != nil {
					t.Errorf("review sent an assign role: %v", body)
				}
				switch want.key {
				case "route", "human", "developer_origin":
					const origin = `{"provider":"environment","target":"env-project","session":"env-session"}`
					if string(body["developer_origin"]) != origin || body["developer"] != nil {
						t.Errorf("review origin = %s, want %s", body["developer_origin"], origin)
					}
					if want.key == "developer_origin" && len(body) != 1 {
						t.Errorf("default reviewer should not send overrides: %v", body)
					}
				case "developer":
					const dev = `{"github_login":"developer","human":true}`
					if body["developer_origin"] != nil || string(body["developer"]) != dev ||
						string(body["github_login"]) != `"reviewer"` || string(body["route"]) != `{"provider":"explicit","target":"review","session":"review-session"}` {
						t.Errorf("developer flags mixed with reviewer or environment: %v", body)
					}
				case "agent developer":
					const dev = `{"github_command":"dev-cli","github_login":"dev","route":{"provider":"explicit","target":"dev-project","session":"dev-session"}}`
					if body["developer_origin"] != nil || string(body["developer"]) != dev || len(body) != 1 {
						t.Errorf("unexpected explicit agent developer: %v", body)
					}
				case "partial environment":
					if len(body) != 0 {
						t.Errorf("partial environment route should not be sent: %v", body)
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/work":
			io.WriteString(w, "[]")
		case "GET /v1/repositories":
			io.WriteString(w, `[
				{"repo":"acme/human","task_mode":"cooperative"},
				{"repo":"acme/unplaced","task_mode":"cooperative","reviewer_route":{"provider":"chat","target":"review"}},
				{"repo":"acme/legacy","task_mode":"legacy"},
				{"repo":"acme/stateless","task_mode":"cooperative","reviewer_route":{"provider":"stateless","target":"review"}},
				{"repo":"acme/prepare","task_mode":"cooperative","reviewer_route":{"provider":"prepare","target":"review"}},
				{"repo":"acme/placement","task_mode":"cooperative","reviewer_route":{"provider":"placement","target":"review"}},
				{"repo":"acme/missing-provider","task_mode":"cooperative","reviewer_route":{"provider":"missing","target":"review"}},
				{"repo":"acme/thread","task_mode":"cooperative","reviewer_route":{"provider":"chat","target":"review"},"review":{"reuse_development_thread":true}},
				{"repo":"acme/channel","task_mode":"cooperative","reviewer_route":{"provider":"chat","target":"review"},"review":{"require_same_channel":true}},
				{"repo":"acme/parent","task_mode":"cooperative","reviewer_route":{"provider":"chat","target":"review","parent":"channel"}},
				{"repo":"acme/session","task_mode":"cooperative","reviewer_route":{"provider":"chat","target":"review","session":"thread"}}
			]`)
		case "GET /v1/runtime":
			io.WriteString(w, `{"providers":[
				{"name":"chat","capabilities":["wake"]},
				{"name":"stateless","capabilities":["prepare","prepare_stateless","wake"]},
				{"name":"prepare","capabilities":["prepare","wake"]},
				{"name":"placement","capabilities":["placement","prepare","wake"]}
			]}`)
		case "POST /v1/work/acme/project/42/review":
			io.WriteString(w, `{"repo":"acme/project","pull_request":{"number":42},"reviewer":{"github_login":"reviewer"},"phase":"review_pending"}`)
		case "GET /healthz":
			io.WriteString(w, `{"status":"ok","revision":"test","gate":"open"}`)
		case "GET /v1/self-check":
			io.WriteString(w, `{"status":"ok"}`)
		default:
			io.WriteString(w, `{"repo":"acme/project"}`)
		}
	})}
	if err := ink.InitializeState(dir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "ink.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	defer server.Close()
	const ref = "acme/project#42"
	for _, tc := range []struct {
		args              []string
		method, path, key string
	}{
		{[]string{"--data", dir, "work", "--json", "list"}, "GET", "/v1/work", ""},
		{[]string{"work", "--data", dir, "show", ref, "--json"}, "GET", "/v1/work/acme/project/42", ""},
		{[]string{"work", "link", ref, "--github-login", "developer", "--human", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/link", "human"},
		{[]string{"work", "link", ref, "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/link", "route"},
		{[]string{"work", "link", "acme/project#43", "--provider", "explicit", "--target", "dev", "--session", "dev-session", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/43/link", "route"},
		{[]string{"work", "assign", ref, "--role", "reviewer", "--data=" + dir, "--github-login", "reviewer", "--human", "--json"}, "POST", "/v1/work/acme/project/42/assign", "human"},
		{[]string{"work", "assign", ref, "--role", "reviewer", "--github-login", "reviewer", "--github-command", "review-cli", "--provider", "explicit", "--target", "review", "--parent", "review-parent", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/assign", "route"},
		{[]string{"review", "https://github.com/acme/project/pull/42", "--github-login", "reviewer", "--github-command", "review-cli", "--provider", "explicit", "--target", "review", "--parent", "review-parent", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/review", "route"},
		{[]string{"review", ref, "--github-login", "reviewer", "--human", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/review", "human"},
		{[]string{"review", ref, "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/review", "developer_origin"},
		{[]string{"review", ref, "--developer-human", "--developer-login", "developer", "--github-login", "reviewer", "--provider", "explicit", "--target", "review", "--session", "review-session", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/review", "developer"},
		{[]string{"review", ref, "--developer-provider", "explicit", "--developer-target", "dev-project", "--developer-session", "dev-session", "--developer-login", "dev", "--developer-command", "dev-cli", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/review", "agent developer"},
		{[]string{"work", "retry", ref, "--json", "--data", dir}, "POST", "/v1/work/acme/project/42/retry", ""},
		{[]string{"work", "confirm-stopped", "--task", "task", ref, "--reason", "verified exit", "--attempt", "attempt", "--stopped", "--data", dir, "--json"}, "POST", "/v1/work/acme/project/42/confirm-stopped", "attempt_id"},
		{[]string{"repo", "list", "--data", dir, "--json"}, "GET", "/v1/repositories", ""},
		{[]string{"repo", "add", "acme/project", "--github-login", "reviewer", "--data", dir, "--json"}, "POST", "/v1/repositories", "reviewer_login"},
		{[]string{"repo", "update", "acme/project", "--data", dir, "--json", "--values", `{"post_approval":null}`}, "PATCH", "/v1/repositories/acme/project", "post_approval"},
		{[]string{"repo", "remove", "acme/project", "--json", "--data", dir}, "DELETE", "/v1/repositories/acme/project", ""},
	} {
		expected <- struct{ method, path, key string }{tc.method, tc.path, tc.key}
		result := captureOperationsOutput(t, tc.args)
		if !json.Valid(result) {
			t.Fatalf("%v returned invalid JSON: %s", tc.args, result)
		}
	}
	t.Setenv("INK_SESSION", "")
	expected <- struct{ method, path, key string }{"POST", "/v1/work/acme/project/42/review", "partial environment"}
	if text := captureOperationsOutput(t, []string{"review", ref, "--data", dir}); string(text) != "Assigned reviewer to acme/project#42 (review_pending).\n" {
		t.Fatalf("unexpected review output: %s", text)
	}
	// Doctor checks daemon health and reads provider capabilities for route validation.
	go func() {
		expected <- struct{ method, path, key string }{"GET", "/healthz", ""}
		expected <- struct{ method, path, key string }{"GET", "/v1/self-check", ""}
		expected <- struct{ method, path, key string }{"GET", "/v1/repositories", ""}
		expected <- struct{ method, path, key string }{"GET", "/v1/runtime", ""}
	}()
	result := captureOperationsOutput(t, []string{"doctor", "--data", dir, "--json"})
	var doctor struct {
		OK     bool
		Checks []doctorCheck
	}
	wantWarnings := []string{
		"acme/human: cooperative repository has no reviewer_route",
		"acme/unplaced: cooperative reviewer_route has neither session nor parent",
		"acme/prepare: cooperative reviewer_route has neither session nor parent",
		"acme/placement: cooperative reviewer_route has neither session nor parent",
		"acme/missing-provider: cooperative reviewer_route has neither session nor parent",
	}
	if err := json.Unmarshal(result, &doctor); err != nil || !doctor.OK || len(doctor.Checks) != 4+len(wantWarnings) {
		t.Fatalf("unexpected doctor report: %s", result)
	}
	for i, want := range wantWarnings {
		check := doctor.Checks[4+i]
		if check.Name != "reviewer_route" || check.Status != "warning" || !strings.Contains(check.Message, want) || !strings.Contains(check.Message, "--parent") {
			t.Errorf("unexpected route check: %+v", check)
		}
	}
}

func TestAssigneeCommandsRejectInvalidFlagsBeforeRequest(t *testing.T) {
	t.Setenv("INK_PROVIDER", "env-provider")
	t.Setenv("INK_TARGET", "env-target")
	t.Setenv("INK_SESSION", "env-session")
	const ref = "acme/project#42"
	for _, command := range [][]string{
		{"work", "link", ref},
		{"work", "assign", ref, "--role", "developer"},
		{"work", "assign", ref, "--role", "reviewer"},
		{"review", ref},
	} {
		for _, flag := range []string{"github-command", "provider", "target", "session", "parent"} {
			if command[1] == "link" && flag == "parent" {
				continue
			}
			args := append(append([]string{}, command...), "--human", "--github-login=person", "--"+flag+"=")
			if flag == "provider" || flag == "target" || flag == "session" {
				for _, routeFlag := range []string{"provider", "target", "session"} {
					if routeFlag != flag {
						args = append(args, "--"+routeFlag+"=route")
					}
				}
			}
			if err := run(args); err == nil || !strings.Contains(err.Error(), "none of the others can be") || !strings.Contains(err.Error(), "human") {
				t.Errorf("%v: %v", args, err)
			}
		}
		args := append(append([]string{}, command...), "--human", "--github-login=  ")
		if err := run(args); err == nil || !strings.Contains(err.Error(), "--github-login is required") {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"work", "link", ref, "--parent", "channel"}, "invalid flags"},
		{[]string{"work", "link", ref, "--provider", "provider", "--target", "target"}, "group [provider target session]"},
		{[]string{"work", "link", ref, "--session="}, "group [provider target session]"},
		{[]string{"work", "link", ref, "--provider", "provider", "--target", "target", "--session="}, "or pass --human"},
		{[]string{"work", "assign", ref, "--role", "developer", "--github-login", "person"}, "group [human provider target]"},
		{[]string{"work", "assign", ref, "--role", "reviewer", "--target", "review", "--github-login", "reviewer"}, "group [provider target]"},
		{[]string{"review", ref, "--github-login", "reviewer", "--github-command", "review-cli"}, "--provider and --target"},
		{[]string{"review", ref, "--provider", "provider", "--target", "review"}, "--github-login is required"},
		{[]string{"review", ref, "--human=false"}, "--provider and --target"},
		{[]string{"review", ref, "--session=review-thread"}, "--provider and --target"},
		{[]string{"review", ref, "--developer-human"}, "--developer-login is required"},
		{[]string{"review", ref, "--developer-login", "dev"}, "--developer-session"},
		{[]string{"review", ref, "--developer-provider", "provider", "--developer-target", "dev"}, "group [developer-provider developer-target developer-session]"},
		{[]string{"review", ref, "--developer-human", "--developer-login", "dev", "--developer-command="}, "none of the others can be"},
		{[]string{"review", ref, "--developer-human", "--developer-login", "dev", "--developer-provider", "provider", "--developer-target", "dev", "--developer-session", "thread"}, "none of the others can be"},
		{[]string{"review", ref, "--developer-parent", "channel"}, "invalid flags"},
	} {
		if err := run(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		}
	}
	t.Setenv("INK_SESSION", "")
	if err := run([]string{"work", "link", ref, "--github-login", "developer"}); err == nil || !strings.Contains(err.Error(), "or pass --human") {
		t.Errorf("partial route from environment: %v", err)
	}
}

func captureOperationsOutput(t *testing.T, args []string) []byte {
	t.Helper()
	return captureCLIStream(t, &os.Stdout, args)
}

func captureCLIStream(t *testing.T, stream **os.File, args []string) []byte {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	original := *stream
	*stream = out
	defer func() { *stream = original }()
	err = run(args)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	result, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCLIRedactsPrivateDaemonErrorDetails(t *testing.T) {
	for _, message := range []string{
		"subprocess stderr: /example/private/key.pem",
		"invalid response from https://user:credential@example.invalid",
		"Authorization: Bearer private-test-credential",
	} {
		err := daemonProblem(http.StatusConflict, message)
		if !strings.Contains(err.Error(), "409") || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "credential") {
			t.Fatalf("unsafe error: %v", err)
		}
	}
	if got := daemonProblem(409, "repository has an in-flight merge"); !strings.Contains(got.Error(), "in-flight merge") {
		t.Fatal(got)
	}
}
