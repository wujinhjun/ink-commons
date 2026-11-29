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
