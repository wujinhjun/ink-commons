//go:build linux || darwin

package ink

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
)

func TestWorkAssigneeContractRejectsInvalidRequests(t *testing.T) {
	f := newHandoffFixture(t)
	before := jsonValue(f.work(t))
	for _, action := range []string{"link", "assign"} {
		t.Run(action, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				change workChange
				want   string
			}{
				{"missing route", workChange{GitHubLogin: "person"}, "human=true (--human in the CLI)"},
				{"command without route", workChange{GitHubLogin: "agent", GitHubCommand: "agent-cli"}, "execution route is required"},
				{"human with route", workChange{Human: true, GitHubLogin: "person", Route: &execution.Route{}}, "cannot be combined"},
				{"human with command", workChange{Human: true, GitHubLogin: "person", GitHubCommand: " agent-cli "}, "cannot be combined"},
				{"human without login", workChange{Human: true, GitHubLogin: " "}, "requires github_login"},
				{"incomplete route", workChange{Route: &execution.Route{Provider: "test"}}, "incomplete execution destination"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					change := tc.change
					if action == "assign" {
						change.Role = "developer"
					}
					out := requestWorkChange(f.s, action, change)
					if out.Code != http.StatusBadRequest || !strings.Contains(out.Body.String(), tc.want) {
						t.Fatalf("got %d %s, want 400 containing %q", out.Code, out.Body, tc.want)
					}
					if !bytes.Equal(jsonValue(f.work(t)), before) {
						t.Fatal("invalid request changed stored work")
					}
				})
			}
		})
	}
}

func TestLinkReplayPreservesWorkAndConflictsDirectToAssign(t *testing.T) {
	for _, human := range []bool{false, true} {
		name := "agent"
		if human {
			name = "human"
		}
		t.Run(name, func(t *testing.T) {
			f := newHandoffFixture(t)
			work := f.work(t)
			work.Linked, work.DeveloperOverride = false, nil
			work.Developer = Assignee{}
			if err := f.s.store.saveWork(work); err != nil {
				t.Fatal(err)
			}
			change := workChange{Human: human, GitHubLogin: " developer "}
			if human {
				change.GitHubCommand = " "
			} else {
				change.GitHubCommand = " dev-cli "
				change.Route = &execution.Route{Provider: "test", Target: "developer", Session: "dev-session"}
			}
			if out := requestWorkChange(f.s, "link", change); out.Code != http.StatusOK {
				t.Fatalf("initial link got %d %s", out.Code, out.Body)
			}
			linked := f.work(t)
			if !linked.Linked || linked.Task == nil || !sameAssignee(linked.Developer, change.assignee()) {
				t.Fatalf("unexpected linked work: %+v", linked)
			}
			before := jsonValue(linked)
			change.GitHubLogin = "DEVELOPER"
			for _, delivering := range []bool{false, true} {
				f.s.delivering[key(linked.Repo, linked.Pull.Number)] = delivering
				out := requestWorkChange(f.s, "link", change)
				if out.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(out.Body.Bytes()), before) {
					t.Fatalf("link replay (delivering=%v) got %d %s", delivering, out.Code, out.Body)
				}
			}
			conflict := change
			conflict.GitHubLogin = "different"
			conflicts := []workChange{conflict}
			if !human {
				conflict = change
				conflict.GitHubCommand = "different-cli"
				conflicts = append(conflicts, conflict)
				conflict = change
				conflict.Route = &execution.Route{Provider: "test", Target: "developer", Session: "different-session"}
				conflicts = append(conflicts, conflict, workChange{Human: true, GitHubLogin: "developer"})
			}
			for _, conflict := range conflicts {
				out := requestWorkChange(f.s, "link", conflict)
				if out.Code != http.StatusConflict || !strings.Contains(out.Body.String(), "ink work assign --role developer") {
					t.Fatalf("link conflict got %d %s", out.Code, out.Body)
				}
			}
			if !bytes.Equal(jsonValue(f.work(t)), before) {
				t.Fatal("link replay or conflict changed stored work")
			}
		})
	}
}

func TestAssignDeveloperReplacesEntireAssignee(t *testing.T) {
	f := newHandoffFixture(t)
	agent := workChange{
		Role: "developer", GitHubLogin: "agent", GitHubCommand: "dev-cli",
		Route: &execution.Route{Provider: "test", Target: "developer", Session: "replacement"},
	}
	for _, change := range []workChange{
		agent,
		{Role: "developer", Human: true, GitHubLogin: "person"},
		{Role: "developer", Route: agent.Route},
	} {
		out := requestWorkChange(f.s, "assign", change)
		if out.Code != http.StatusOK {
			t.Fatalf("assign got %d %s", out.Code, out.Body)
		}
		if got := f.work(t).Developer; !sameAssignee(got, change.assignee()) {
			t.Fatalf("stored developer = %+v, want %+v", got, change.assignee())
		}
	}
}

func requestWorkChange(s *Service, action string, change workChange) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/v1/work/acme/project/42/"+action, bytes.NewReader(jsonValue(change))))
	return out
}
