//go:build linux || darwin

package ink

import (
	"net/http"
	"slices"
	"strings"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink/statedb"
)

type globalAllocation struct {
	WorkspaceAllocation
	Repository string `json:"repository,omitempty"`
}

func (s *Service) globalWorkspaces(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.db.QueryContext(r.Context(), "SELECT "+workspaceColumns+`, COALESCE(repository, '')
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
		var repo string
		allocation, err := readWorkspace(rows, &repo)
		if err != nil {
			fail(w, err)
			return
		}
		allocations = append(allocations, globalAllocation{allocation, repo})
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
	rows, err := statedb.New(s.store.db).ListPushes(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	cutoff := pushCutoff(s.now())
	pushes := []Push{}
	for i := len(rows) - 1; i >= 0 && rows[i].ObservedAt > cutoff; i-- {
		if repo != "" && rows[i].Repo != repo {
			continue
		}
		push, err := decodePush(rows[i])
		if err != nil {
			fail(w, err)
			return
		}
		pushes = append(pushes, push)
	}
	reply(w, 200, pushes)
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
		{"prepare", true}, {"status", monitor}, {"stop", monitor}, {"wake", wake},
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
