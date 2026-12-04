//go:build linux || darwin

package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/ink"
)

func TestRegisterDetectsGitRemoteAndUsesLocalDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ink-reg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("INK_DATA_DIR", dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "ink.sock"))
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan ink.Repository, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/repositories" || r.Method != "POST" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var repo ink.Repository
		if err := json.NewDecoder(r.Body).Decode(&repo); err != nil {
			t.Error(err)
		}
		received <- repo
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(repo)
	})}
	go server.Serve(ln)
	defer server.Close()
	checkout := t.TempDir()
	for _, args := range [][]string{{"init", checkout}, {"-C", checkout, "remote", "add", "origin", "git@github.com:Acme/Project.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	cwd, _ := os.Getwd()
	if err := os.Chdir(checkout); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := run([]string{"register", "--github-login", "reviewer", "--provider", "chat", "--target", "review-project"}); err != nil {
		t.Fatal(err)
	}
	repo := <-received
	if repo.Repo != "acme/project" || repo.ReviewerLogin != "reviewer" || repo.ReviewerRoute.Target != "review-project" {
		t.Fatalf("bad registration: %+v", repo)
	}
}

func TestRepositoryDefaultsAndApprovalConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, test := range []struct {
		body  string
		valid bool
	}{
		{`{"repositories":[],"repository_defaults":{"reviewer_login":"reviewer","post_approval":{"command":["/usr/local/bin/after-approval","--notify"]}}}`, true},
		{`{"repository_defaults":{"post_approval":{"command":["relative"]}}}`, false},
		{`{"repository_defaults":{"post_approval":{"command":["/bin/true"],"timeout_seconds":-1}}}`, false},
		{`{"repository_defaults":{"repo":"acme/project"}}`, false},
		{`{"repository_defaults":{"auto_merge":{"enabled":true,"method":"unsafe"}}}`, false},
	} {
		if err := os.WriteFile(path, []byte(test.body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := loadConfig(path)
		if (err == nil) != test.valid {
			t.Fatalf("config %s: %v", test.body, err)
		}
		if test.valid && (cfg.RepositoryDefaults.ReviewerLogin != "reviewer" || cfg.RepositoryDefaults.PostApproval == nil) {
			t.Fatal("lost defaults")
		}
	}
}

func TestRegisterExplicitRouteRequiresProviderAndTarget(t *testing.T) {
	for _, flag := range []string{"--parent=channel", "--session=thread", "--provider=chat", "--target=project", "--provider=", "--session="} {
		if err := run([]string{"register", "acme/project", flag}); err == nil || !strings.Contains(err.Error(), "--provider and --target are required") {
			t.Errorf("register %s: %v", flag, err)
		}
	}
}

func TestRepositoryWriteWarningsUseEffectivePolicyInTextMode(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ink-reg-warning-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	listener, err := net.Listen("unix", filepath.Join(dir, "ink.sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/repositories":
			var repo ink.Repository
			if err := json.NewDecoder(r.Body).Decode(&repo); err != nil {
				t.Errorf("invalid registration: %v", err)
				http.Error(w, "invalid registration", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			repo.TaskMode = "cooperative"
			_ = json.NewEncoder(w).Encode(repo)
		case "PATCH /v1/repositories/acme/project":
			io.WriteString(w, `{"repo":"acme/project","task_mode":"cooperative","reviewer_login":"human","reviewer_route":{"provider":"chat","target":"reviews"}}`)
		case "PATCH /v1/repositories/acme/webhook":
			io.WriteString(w, `{"repo":"acme/webhook","task_mode":"cooperative","reviewer_route":{"provider":"webhook","target":"reviews"}}`)
		case "GET /v1/runtime":
			io.WriteString(w, `{"providers":[
				{"name":"webhook","capabilities":["prepare","prepare_stateless","wake"]},
				{"name":"chat","capabilities":["prepare","placement","wake"]}
			]}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})}
	go server.Serve(listener)
	defer server.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"register", "acme/project", "--github-login", "human"}, "has no reviewer_route"},
		{[]string{"repo", "update", "acme/project", "--values", `{"reviewer_login":"human"}`}, "has neither session nor parent"},
		{[]string{"register", "acme/webhook", "--github-login", "reviewer", "--provider", "webhook", "--target", "reviews"}, ""},
		{[]string{"repo", "update", "acme/webhook", "--values", `{"reviewer_route":{"provider":"webhook","target":"reviews"}}`}, ""},
	} {
		args := append([]string{"--data", dir}, tc.args...)
		warning := captureCLIStream(t, &os.Stderr, args)
		if tc.want == "" && len(warning) != 0 {
			t.Errorf("unexpected warning for valid parentless route: %s", warning)
		}
		if tc.want != "" && (!strings.Contains(string(warning), "ink: warning: acme/project:") ||
			!strings.Contains(string(warning), tc.want) || !strings.Contains(string(warning), "--parent")) {
			t.Errorf("unexpected warning: %s", warning)
		}
		args = append(args, "--json")
		output := captureOperationsOutput(t, args)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(output, &fields); err != nil || string(fields["task_mode"]) != `"cooperative"` || fields["warnings"] != nil {
			t.Errorf("unexpected repository JSON: %s", output)
		}
		if warning := captureCLIStream(t, &os.Stderr, args); len(warning) != 0 {
			t.Errorf("unexpected stderr in JSON mode: %s", warning)
		}
	}
}
