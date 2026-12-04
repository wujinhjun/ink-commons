//go:build linux || darwin

package ink

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink/statedb"
)

type globalAllocation struct {
	ID         string `json:"id"`
	Repository string `json:"repository,omitempty"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Ref        string `json:"ref,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Head       string `json:"head"`
	TaskID     string `json:"task_id,omitempty"`
	Provider   string `json:"provider,omitempty"`
}

func (s *Service) globalWorkspaces(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.db.QueryContext(r.Context(), `SELECT id, COALESCE(repository, ''), kind, state, ref, branch, head, task_id,
		COALESCE(owner_route ->> '$.provider', '')
		FROM workspace_allocations a
		WHERE a.rowid IN (SELECT MAX(rowid) FROM workspace_allocations GROUP BY path)
		AND state <> 'removed' ORDER BY a.rowid DESC`)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()

	allocations := []globalAllocation{}
	for rows.Next() {
		var a globalAllocation
		if err := rows.Scan(&a.ID, &a.Repository, &a.Kind, &a.State, &a.Ref, &a.Branch, &a.Head, &a.TaskID, &a.Provider); err != nil {
			fail(w, err)
			return
		}
		allocations = append(allocations, a)
	}
	if err := rows.Err(); err != nil {
		fail(w, err)
		return
	}
	reply(w, 200, struct {
		Allocations []globalAllocation `json:"allocations"`
		FullSlots   int                `json:"full_slots"`
	}{allocations, s.fullWorkspaceSlots})
}

func (s *Service) listPushes(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(r.URL.Query().Get("repo"))
	if repo != "" && !ValidRepository(repo) {
		fail(w, apiError{400, "expected owner/repo"})
		return
	}
	ctx := r.Context()
	q := statedb.New(s.store.db)
	cutoff := pushCutoff(s.now())
	pushes := []pushSummary{}
	if repo == "" {
		rows, err := q.ListRecentPushes(ctx, cutoff)
		if err != nil {
			fail(w, err)
			return
		}
		for _, row := range rows {
			pushes = append(pushes, summarizePush(row))
		}
	} else {
		rows, err := q.ListRecentRepositoryPushes(ctx, statedb.ListRecentRepositoryPushesParams{Repo: repo, Cutoff: cutoff})
		if err != nil {
			fail(w, err)
			return
		}
		for _, row := range rows {
			pushes = append(pushes, summarizePush(statedb.ListRecentPushesRow(row)))
		}
	}
	reply(w, 200, pushes)
}

type pushSummary struct {
	Repo     string    `json:"repo"`
	Ref      string    `json:"ref"`
	SHA      string    `json:"sha"`
	At       time.Time `json:"at"`
	Provider string    `json:"provider,omitempty"`
}

func summarizePush(row statedb.ListRecentPushesRow) pushSummary {
	return pushSummary{row.Repo, row.Ref, row.Sha, time.Unix(0, row.ObservedAt).UTC(), row.Provider}
}

type providerSummary struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Managed      bool     `json:"managed"`
	RequireACK   bool     `json:"require_ack"`
}

func summarizeProvider(name string, provider execution.Executor) providerSummary {
	_, blocked := provider.(execution.TaskBlockedNotifier)
	_, history := provider.(execution.ConversationReader)
	_, notify := provider.(execution.Notifier)
	_, placement := provider.(execution.PlacementResolver)
	_, monitor := provider.(execution.Monitor)
	_, wake := provider.(execution.TaskWaker)
	operations := []struct {
		name        string
		implemented bool
	}{
		{"blocked_notice", blocked}, {"conversation_context", history},
		{"deliver", true}, {"notify", notify}, {"placement", placement},
		{"prepare", true}, {"prepare_stateless", false}, {"status", monitor}, {"stop", monitor}, {"wake", wake},
	}

	info := providerSummary{Name: name, Capabilities: []string{}}
	for _, operation := range operations {
		if execution.Supports(provider, operation.name, operation.implemented) {
			info.Capabilities = append(info.Capabilities, operation.name)
		}
	}
	if declared, ok := provider.(interface{ Managed() bool }); ok {
		info.Managed = declared.Managed()
	}
	if ack, ok := provider.(execution.NotificationACKProvider); ok {
		info.RequireACK = ack.NotificationACKRequired()
	}
	return info
}

func (s *Service) runtimeInfo(w http.ResponseWriter, _ *http.Request) {
	providers := make([]providerSummary, 0, len(s.providers))
	for name, provider := range s.providers {
		providers = append(providers, summarizeProvider(name, provider))
	}
	slices.SortFunc(providers, func(a, b providerSummary) int { return strings.Compare(a.Name, b.Name) })
	s.mu.Lock()
	delivering := len(s.delivering)
	s.mu.Unlock()
	reply(w, 200, struct {
		Version            string            `json:"version"`
		Revision           string            `json:"revision"`
		PollSeconds        int               `json:"poll_seconds"`
		ConfigOnly         bool              `json:"config_only"`
		PollGateOpen       bool              `json:"poll_gate_open"`
		WorkspaceFullSlots int               `json:"workspace_full_slots"`
		Providers          []providerSummary `json:"providers"`
		DeliveringCount    int               `json:"delivering_count"`
	}{BuildVersion, BuildRevision, s.config.PollSeconds, s.config.ConfigOnly, s.pollReady(), s.fullWorkspaceSlots, providers, delivering})
}
