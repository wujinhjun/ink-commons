//go:build linux || darwin

package ink

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/web"
)

func TestDashboardFromDaemonWork(t *testing.T) {
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	s, _ := centralConfigService(t, Config{Now: func() time.Time { return now }, ConfigOnly: true}, nil)
	oldHead, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	pr := Work{Repo: "acme/project", Phase: "review_pending", Pull: Pull{Number: 1, Title: "Cross-head fixture"},
		History: []*Task{{ID: "old-task", SHA: oldHead, Role: "developer", CreatedAt: now.Add(-time.Hour),
			Runs: []Attempt{{ID: "old-attempt", State: "unknown", Error: "uncertain", CreatedAt: now.Add(-time.Minute)}}}},
		Task:   &Task{ID: "new-task", SHA: head, Role: "reviewer", CreatedAt: now},
		Alerts: []Alert{{ID: "legacy", Code: "legacy_unresolved", SHA: head, CreatedAt: now.Add(-time.Second)}},
	}
	pr.Pull.Head.SHA = head
	pr.refreshWorkflow(now, Reliability{}.defaults())
	if err := s.store.saveWork(&pr); err != nil {
		t.Fatal(err)
	}

	full := lifecycleRequest(t, s, "GET", "/v1/work", "", 200)
	unknown := lifecycleRequest(t, s, "GET", "/v1/work?view=unknown", "", 200)
	if !bytes.Equal(full.Body.Bytes(), unknown.Body.Bytes()) {
		t.Fatal("an unknown query changed the legacy list")
	}

	// This independent merged PR has enough retired request history to exceed
	// the web client's aggregate response cap. The legacy list still sends it.
	oldActivity := now.Add(-time.Second)
	activity := time.Date(2026, 6, 10, 11, 0, 0, 123, time.FixedZone("UTC-2", -2*60*60))
	merged := Work{Repo: pr.Repo, Phase: "merged",
		Pull: Pull{Number: 2, Title: "Waiting for merge ACK", State: "closed", Merged: true, UpdatedAt: &oldActivity},
		History: []*Task{{ID: "large-task", SHA: oldHead, Runs: []Attempt{{ID: "large-attempt", State: "succeeded",
			Request: execution.Delivery{Feedback: strings.Repeat("x", 33<<20)}, EndedAt: activity}}}},
		Notifications: []NotificationRun{{Notification: execution.Notification{EventID: "merge-event", Event: "pr_merged", SHA: head},
			State: "awaiting_ack", RequireACK: true, StartedAt: now.Add(-time.Minute)}},
	}
	merged.Pull.Head.SHA = head
	merged.refreshWorkflow(now, Reliability{}.defaults())
	if err := s.store.saveWork(&merged); err != nil {
		t.Fatal(err)
	}
	legacy := lifecycleRequest(t, s, "GET", "/v1/work", "", 200)
	if legacy.Body.Len() <= 32<<20 || !bytes.Contains(legacy.Body.Bytes(), []byte(`"request":{"feedback":`)) {
		t.Fatalf("legacy list lost history, response size %d", legacy.Body.Len())
	}
	out := lifecycleRequest(t, s, "GET", "/v1/work?view=summary", "", 200)
	var summaries []workSummary
	if err := json.Unmarshal(out.Body.Bytes(), &summaries); err != nil || len(summaries) != 2 || out.Body.Len() > 2048 {
		t.Fatalf("summary projection: %s (%v)", out.Body, err)
	}
	if !summaries[1].LastActivity.Equal(activity) || !reflect.DeepEqual(summaries[1].AlertCodes, []string{"merge_notification_unresolved"}) {
		t.Fatalf("merged summary: %+v", summaries[1])
	}

	dir, err := os.MkdirTemp("/tmp", "ink-work-summary-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "ink.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	daemon := &http.Server{Handler: s.Handler()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = daemon.Serve(listener)
	}()
	t.Cleanup(func() { daemon.Close(); <-done })
	bff, err := web.New(web.Options{Socket: socket})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, result any) {
		t.Helper()
		out := httptest.NewRecorder()
		bff.ServeHTTP(out, httptest.NewRequest("GET", "http://localhost"+path, nil))
		if err := json.Unmarshal(out.Body.Bytes(), result); out.Code != 200 || err != nil {
			t.Fatalf("%s: %d %s (%v)", path, out.Code, out.Body, err)
		}
	}
	var detail struct {
		Data struct {
			Rounds []struct {
				Head    string `json:"head_sha"`
				Current bool   `json:"current"`
				Events  []struct {
					Kind      string `json:"kind"`
					State     string `json:"state"`
					TaskID    string `json:"task_id"`
					AttemptID string `json:"attempt_id"`
				}
			}
		}
	}
	get("/api/v1/work/acme/project/1", &detail)
	heads := map[string]string{}
	for _, round := range detail.Data.Rounds {
		for _, event := range round.Events {
			if event.Kind == "alert" {
				heads[event.State] = round.Head
				if event.State == "execution_unresolved" && (event.TaskID != "old-task" || event.AttemptID != "old-attempt" || round.Current) {
					t.Fatalf("incorrect execution alert: %+v", event)
				}
			}
		}
	}
	if !reflect.DeepEqual(heads, map[string]string{"execution_unresolved": oldHead, "legacy_unresolved": ""}) {
		t.Fatalf("alert attribution: %v", heads)
	}
	var overview struct {
		Data struct {
			Counts map[string]int
			Work   []struct {
				Number int
				Bucket string
			}
			Unavailable []string
		}
	}
	get("/api/v1/overview", &overview)
	if len(overview.Data.Unavailable) > 0 || len(overview.Data.Work) != 2 || overview.Data.Work[0].Number != 2 ||
		overview.Data.Work[0].Bucket != "attention" || overview.Data.Counts["attention"] != 2 {
		t.Fatalf("overview: %+v", overview.Data)
	}
}

func TestWorkSummaryBackfillsV7Ledger(t *testing.T) {
	cfg := Config{ConfigOnly: true}
	s, path := centralConfigService(t, cfg, nil)
	work := &Work{Repo: "acme/project", Pull: Pull{Number: 42, Title: "Legacy item"}, Phase: "draft"}
	if err := s.store.saveWork(work); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec("DROP TABLE work_summaries"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reopened, err := NewService(cfg, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reopened.Close() })
	assertTitle := func(title string) {
		t.Helper()
		got, err := reopened.store.listWorkSummaries(ctx)
		if err != nil || len(got) != 1 || got[0].Title != title {
			t.Fatalf("summaries: %+v (%v), want %q", got, err, title)
		}
	}
	assertTitle("Legacy item")
	work.Pull.Title = "Current item"
	if err := reopened.store.saveWork(work); err != nil {
		t.Fatal(err)
	}
	assertTitle("Current item")
	if _, err := reopened.store.db.Exec("DELETE FROM work_items WHERE id = ?", keyForWork(work)); err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.store.listWorkSummaries(ctx); err != nil || len(got) != 0 {
		t.Fatalf("deleted work left a summary: %+v (%v)", got, err)
	}
}

func TestWorkSummaryBackfillSkipsMalformedArchivedRecordOnUpgrade(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := InitializeState(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateDatabase)
	repo := Repository{Repo: "acme/project", ReviewerLogin: "reviewer"}
	cfg := Config{Repositories: []Repository{repo}}
	s, err := NewService(cfg, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	pendingPull := Pull{Number: 12, Title: "Pending closed PR", State: "closed"}
	pendingPull.Head.SHA = sha
	pendingWork := &Work{
		Repo:       repo.Repo,
		Pull:       pendingPull,
		Linked:     true,
		AutoMerges: []AutoMergeRun{{State: "pending", SHA: sha, RequestID: testStackRequestID}},
	}
	pendingWork.derive(time.Now())
	if err := s.store.saveWork(pendingWork); err != nil {
		t.Fatal(err)
	}
	for _, number := range []int{97, 98, 99} {
		archivedPull := Pull{Number: number, Title: "Archived PR", State: "closed"}
		archivedPull.Head.SHA = sha
		archivedWork := &Work{Repo: repo.Repo, Pull: archivedPull, Linked: true}
		archivedWork.derive(time.Now())
		if err := s.store.saveWork(archivedWork); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate upgrading from an older v7 ledger with malformed archived rows
	// (invalid JSON, JSON null, and mismatched PR identity pointing at #12)
	// and no derived work_summaries table yet.
	for id, payload := range map[string]string{
		"acme/project#99": "broken",
		"acme/project#98": "null",
		"acme/project#97": `{"repo":"acme/project","pull_request":{"number":12,"title":"Spoofed"}}`,
	} {
		if _, err := s.store.db.Exec("UPDATE work_items SET payload = ? WHERE id = ?", payload, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.store.db.Exec("DROP TABLE work_summaries"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	reopened, err := NewService(cfg, path, nil)
	if err != nil {
		t.Fatalf("NewService failed with malformed archived payload: %v", err)
	}
	defer reopened.Close()

	for id, want := range map[string]string{
		"acme/project#99": "broken",
		"acme/project#98": "null",
		"acme/project#97": `{"repo":"acme/project","pull_request":{"number":12,"title":"Spoofed"}}`,
	} {
		var raw string
		if err := reopened.store.db.QueryRow("SELECT payload FROM work_items WHERE id = ?", id).Scan(&raw); err != nil || raw != want {
			t.Fatalf("raw ledger record %s was not preserved: payload=%q want=%q err=%v", id, raw, want, err)
		}
	}
	summaries, err := reopened.store.listWorkSummaries(context.Background())
	if err != nil || len(summaries) != 1 || summaries[0].Number != 12 || summaries[0].Title != "Pending closed PR" {
		t.Fatalf("expected only valid PR #12 with original title in summaries, got %+v (%v)", summaries, err)
	}

	var readNumbers []int
	reopened.up.github = "https://stub.invalid"
	reopened.up.http.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		out := httptest.NewRecorder()
		switch {
		case r.URL.Path == "/repos/acme/project/pulls" && r.URL.Query().Get("state") == "open":
			reply(out, 200, []Pull{})
		case r.URL.Path == "/repos/acme/project/pulls/12" && r.Method == http.MethodGet:
			readNumbers = append(readNumbers, 12)
			reply(out, 200, pendingPull)
		default:
			t.Fatalf("unexpected GitHub request: %s %s", r.Method, r.URL)
		}
		return out.Result(), nil
	})
	if err := pollRepoForTest(context.Background(), reopened, repo); err != nil {
		t.Fatalf("polling valid PR failed after upgrade: %v", err)
	}
	if !reflect.DeepEqual(readNumbers, []int{12}) {
		t.Fatalf("unexpected polled PRs: %v", readNumbers)
	}
	reconciled, err := reopened.store.loadWork(key(repo.Repo, 12))
	if err != nil || reconciled == nil || reconciled.AutoMerges[0].State != "failed" {
		t.Fatalf("pending PR was not reconciled after upgrade: %+v (%v)", reconciled, err)
	}

	// If an existing summary becomes outdated after a work_items row is corrupted,
	// reopening removes the stale summary while preserving the raw ledger record.
	if _, err := reopened.store.db.Exec("UPDATE work_items SET revision = revision + 1, payload = 'broken' WHERE id = 'acme/project#12'"); err != nil {
		t.Fatal(err)
	}
	reopened.Close()

	reopenedAgain, err := NewService(cfg, path, nil)
	if err != nil {
		t.Fatalf("reopen after stale summary corruption failed: %v", err)
	}
	defer reopenedAgain.Close()
	summaries, err = reopenedAgain.store.listWorkSummaries(context.Background())
	if err != nil || len(summaries) != 0 {
		t.Fatalf("stale summary was not cleared for corrupted row: %+v (%v)", summaries, err)
	}
}
