//go:build linux || darwin

package ink

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
	"github.com/wujinhjun/ink-commons/internal/workspace"
)

func TestGlobalWorkspaceInventory(t *testing.T) {
	s, _ := centralConfigService(t, Config{WorkspaceFullSlots: 3, ConfigOnly: true}, nil)
	read := func(path string) []globalAllocation {
		t.Helper()
		var result struct {
			Allocations []globalAllocation `json:"allocations"`
			FullSlots   int                `json:"full_slots"`
		}
		out := lifecycleRequest(t, s, "GET", path, "", 200)
		if err := json.Unmarshal(out.Body.Bytes(), &result); err != nil || result.FullSlots != 3 || result.Allocations == nil {
			t.Fatalf("inventory: %s (%v)", out.Body, err)
		}
		return result.Allocations
	}
	if allocations := read("/v1/workspaces"); len(allocations) != 0 {
		t.Fatal(allocations)
	}
	ctx := context.Background()
	source, _ := workspaceTestSource(t)
	common, err := workspace.CommonDir(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []WorkspaceAllocation{
		{ID: "old", Path: "/missing/first", State: "released"},
		{ID: "new", Path: "/missing/first", State: "active", TaskID: "task", Owner: &execution.Route{Provider: "chat", Target: "PRIVATE_TARGET", Session: "PRIVATE_SESSION", Parent: "PRIVATE_PARENT"}},
		{ID: "released", Path: "/missing/second", State: "released"},
		{ID: "removed", Path: "/missing/second", State: "removed"},
	} {
		row.RequestID, row.Source, row.Common, row.Kind = row.ID, source, common, "full"
		if err := insertWorkspace(ctx, s.store.db, row, "acme/repo"); err != nil {
			t.Fatal(err)
		}
	}
	got := read("/v1/workspaces?repo=")
	if len(got) != 1 || got[0].ID != "new" || got[0].TaskID != "task" || got[0].Repository != "acme/repo" || got[0].Provider != "chat" {
		t.Fatal(got)
	}
	global := lifecycleRequest(t, s, "GET", "/v1/workspaces", "", 200).Body.String()
	for _, private := range []string{"PRIVATE_", `"path"`, `"source"`, `"git_common_dir"`, `"request_id"`, `"owner"`} {
		if strings.Contains(global, private) {
			t.Fatalf("global allocation exposed %q: %s", private, global)
		}
	}
	path := "/v1/workspaces?repo=" + source
	if os.Geteuid() == 0 {
		lifecycleRequest(t, s, "GET", path, "", 403)
		return
	}
	old := lifecycleRequest(t, s, "GET", path, "", 200).Body.String()
	if !strings.Contains(old, `"worktrees"`) || !strings.Contains(old, `"id":"new"`) || !strings.Contains(old, "PRIVATE_SESSION") || strings.Contains(old, "full_slots") {
		t.Fatal(old)
	}
}

func TestListPushesReadOnly(t *testing.T) {
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	s, _ := centralConfigService(t, Config{Now: func() time.Time { return now }, ConfigOnly: true}, nil)
	rows := []Push{
		{Repo: "acme/project", Ref: "expired", At: now.Add(-7 * 24 * time.Hour)},
		{Repo: "acme/project", Ref: "old", At: now.Add(-time.Hour), Route: execution.Route{Provider: "chat", Target: "PRIVATE_TARGET", Session: "PRIVATE_SESSION", Parent: "PRIVATE_PARENT"}},
		{Repo: "acme/other", Ref: "new", At: now},
	}
	if err := s.store.savePushes(rows, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for filter, want := range map[string][]string{"": {"new", "old"}, "?repo=ACME/PROJECT": {"old"}, "?repo=acme/empty": {}} {
		var pushes []pushSummary
		out := lifecycleRequest(t, s, "GET", "/v1/pushes"+filter, "", 200)
		if err := json.Unmarshal(out.Body.Bytes(), &pushes); err != nil || pushes == nil {
			t.Fatalf("pushes: %s (%v)", out.Body, err)
		}
		refs := []string{}
		for _, push := range pushes {
			refs = append(refs, push.Ref)
			if push.Ref == "old" && push.Provider != "chat" {
				t.Fatal(out.Body)
			}
		}
		if strings.Contains(out.Body.String(), "PRIVATE_") || strings.Contains(out.Body.String(), `"route"`) {
			t.Fatalf("push observation exposed the route: %s", out.Body)
		}
		if !reflect.DeepEqual(refs, want) {
			t.Fatalf("%q: %v, want %v", filter, refs, want)
		}
	}
	lifecycleRequest(t, s, "GET", "/v1/pushes?repo=bad", "", 400)
	var count int
	if err := s.store.db.QueryRow("SELECT COUNT(*) FROM pushes").Scan(&count); err != nil || count != len(rows) {
		t.Fatalf("read changed storage: %d (%v)", count, err)
	}
}

func TestRuntimeSummary(t *testing.T) {
	agent, err := httpagent.New(http.DefaultClient, "https://private.example", "secret-token", []string{"stop", "notify", "deliver", "status"}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(t.TempDir(), "private-gate")
	s, _ := centralConfigService(t, Config{PollGate: gate, PollSeconds: 17, WorkspaceFullSlots: 5},
		map[string]execution.Executor{"zeta": agent, "alpha": agent})
	s.delivering["private-pr"] = true
	out := lifecycleRequest(t, s, "GET", "/v1/runtime", "", 200)
	var got struct {
		Version         string
		Revision        string
		PollSeconds     int  `json:"poll_seconds"`
		PollGateOpen    bool `json:"poll_gate_open"`
		FullSlots       int  `json:"workspace_full_slots"`
		DeliveringCount int  `json:"delivering_count"`
		Providers       []providerSummary
	}
	if err := json.Unmarshal(out.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []providerSummary{
		{"alpha", []string{"deliver", "notify", "status", "stop"}, true, true},
		{"zeta", []string{"deliver", "notify", "status", "stop"}, true, true},
	}
	if got.Version != BuildVersion || got.Revision != BuildRevision || got.PollSeconds != 17 || got.FullSlots != 5 ||
		got.PollGateOpen || got.DeliveringCount != 1 || !reflect.DeepEqual(got.Providers, want) {
		t.Fatal(out.Body)
	}
	for _, secret := range []string{"private.example", "secret-token", "private-gate", "private-pr", "token_env"} {
		if strings.Contains(out.Body.String(), secret) {
			t.Errorf("runtime leaked %q", secret)
		}
	}
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if out := lifecycleRequest(t, s, "HEAD", "/v1/runtime", "", 200); !strings.Contains(out.Body.String(), `"poll_gate_open":true`) {
		t.Fatal(out.Body)
	}
}
