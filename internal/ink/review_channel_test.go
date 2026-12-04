//go:build linux || darwin

package ink

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/adaptertest"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
)

func TestRequireSameReviewChannel(t *testing.T) {
	cases := []struct {
		name, parent, session, wantSession, wantError string
		reuse, allocate, disabled, restoreAccess      bool
	}{
		{name: "default placement", wantSession: "session:999", allocate: true},
		{name: "reuse developer thread", reuse: true, wantSession: "session:123"},
		{name: "retry default placement after access restored", wantSession: "session:999", allocate: true, restoreAccess: true, wantError: "adapter placement: upstream HTTP 403"},
		{name: "retry thread reuse after access restored", reuse: true, wantSession: "session:123", restoreAccess: true, wantError: "adapter placement: upstream HTTP 403"},
		{name: "same parent", parent: "77", wantSession: "session:999", allocate: true},
		{name: "same channel session", session: "session:456:22", wantSession: "session:456:22"},
		{name: "cross-channel parent", parent: "88", wantError: "review and development parents differ"},
		{name: "cross-channel session", session: "session:789", wantError: "review and development parents differ"},
		{name: "destination is unavailable", session: "session:555", wantError: "adapter placement: upstream HTTP 403"},
		{name: "disabled permits cross-channel session", session: "session:789", wantSession: "session:789", disabled: true},
	}
	for _, mode := range []string{"legacy", "cooperative"} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				var allocations, deliveries, sourceReads int
				sourceReadable := !tc.restoreAccess
				e := adaptertest.New(t, func(_ context.Context, req httpagent.Request) (res httpagent.Response, err error) {
					switch req.Operation {
					case "placement":
						sourceReads++
						if req.Task.Source == nil || req.Task.Source.Session != "session:123" ||
							req.Route.Session != tc.session || req.Route.Parent != tc.parent ||
							req.Task.RequireSameChannel != !tc.disabled || req.Task.ReuseDevelopmentThread != tc.reuse {
							t.Errorf("wrong placement input: %+v, %+v", req.Route, req.Task)
						}
						if !sourceReadable || req.Route.Session == "session:555" {
							return res, httpagent.Problem(http.StatusForbidden)
						}
						p := &execution.ReviewPlacement{Parent: req.Route.Parent, SourceParent: "77", Session: req.Route.Session}
						if p.Parent == "" {
							p.Parent = "77"
						}
						if p.Session == "session:789" {
							p.Parent = "88"
						}
						if tc.reuse {
							p.Session = "session:123"
						}
						res.Placement = p
					case "prepare":
						allocations++
						if req.Route.Session != "" || req.Route.Parent != "77" || req.Allocation == nil || req.Mode != "create" {
							t.Errorf("unexpected allocation request: %+v", req)
						}
						res.Session = "session:999"
					case "wake", "deliver":
						deliveries++
						if (req.Operation == "wake") != (mode == "cooperative") || req.Route.Session != tc.wantSession {
							t.Errorf("wrong dispatch request: %+v", req)
						}
						res.Status = "accepted"
					default:
						t.Errorf("unexpected operation %q", req.Operation)
						err = httpagent.Problem(http.StatusNotImplemented)
					}
					return res, err
				}, false, "placement", "prepare", "wake", "deliver")
				route := &execution.Route{Provider: "chat", Target: "reviewer", Parent: tc.parent, Session: tc.session}
				repo := Repository{
					Repo: "acme/project", TaskMode: mode, ReviewerLogin: "reviewer",
					ReviewerRoute: route,
					Review:        &ReviewFeatures{RequireSameChannel: !tc.disabled, ReuseDevelopmentThread: tc.reuse},
				}
				s, err := newFixtureService(t, Config{Repositories: []Repository{repo}}, filepath.Join(t.TempDir(), stateDatabase), map[string]execution.Executor{"chat": e})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { s.Close() })
				p := Pull{Number: 42, State: "open", URL: "https://github.com/acme/project/pull/42"}
				p.Head.SHA = strings.Repeat("a", 40)
				st, err := loadFixture(s.store)
				if err != nil {
					t.Fatal(err)
				}
				seed := &Work{
					Repo: repo.Repo, Pull: p, Linked: true,
					Developer: Assignee{Route: &execution.Route{Provider: "chat", Target: "developer", Session: "session:123"}},
					Reviewer:  Assignee{GitHubLogin: "reviewer", Route: route},
				}
				seed.ReviewerOverride = cloneAssignee(seed.Reviewer)
				seed.DeveloperOverride = cloneAssignee(seed.Developer)
				st.Work[key(repo.Repo, p.Number)] = seed
				if err := saveFixture(s.store, st); err != nil {
					t.Fatal(err)
				}
				if err := s.observe(repo, p, nil); err != nil {
					t.Fatal(err)
				}
				w := notificationWork(t, s, repo, p)
				f := &handoffFixture{s: s}
				token := strings.Repeat("a", 32)
				if mode == "cooperative" && !tc.disabled && tc.session != "" {
					f.claim(t, w.Task, token, 409)
				}
				if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
					t.Fatal(err)
				}
				w = notificationWork(t, s, repo, p)
				if tc.wantError != "" {
					diagnostic := w.Task.Error
					if mode == "cooperative" {
						diagnostic = w.Task.Handoff.Wake.Error
						if w.Task.Handoff.Wake.Attempts != 0 || w.Task.Handoff.Wake.Preparation != "" {
							t.Fatal("invalid route reserved a wake or allocation")
						}
						if tc.session != "" {
							f.claim(t, w.Task, token, 409)
						}
					}
					if !strings.Contains(diagnostic, tc.wantError) || deliveries != 0 || allocations != 0 ||
						w.Task.Attempts != 0 || w.Task.Delivery != "pending" {
						t.Fatalf("invalid route was dispatched or lost its diagnostic: %+v", w.Task)
					}
					if !tc.restoreAccess {
						return
					}
					if sourceReads != 1 {
						t.Fatalf("first dispatch attempted %d source reads", sourceReads)
					}
					sourceReadable = true
					if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
						t.Fatal(err)
					}
					w = notificationWork(t, s, repo, p)
					if sourceReads != 2 {
						t.Fatalf("retry resolved the source more than once: %d total reads", sourceReads)
					}
					if mode == "legacy" && (w.Task.Attempts != 1 || w.Task.Delivery != "accepted" || w.Task.Error != "") {
						t.Fatalf("retry did not start the first legacy attempt: %+v", w.Task)
					}
					if mode == "cooperative" && (w.Task.Handoff.Wake.Attempts != 1 || w.Task.Handoff.Wake.Error != "") {
						t.Fatalf("retry did not start the first cooperative wake: %+v", w.Task.Handoff.Wake)
					}
				}
				if deliveries != 1 || allocations > 1 || (allocations == 1) != tc.allocate || w.Reviewer.Route.Session != tc.wantSession {
					t.Fatalf("delivery=%d allocation=%d reviewer=%+v", deliveries, allocations, w.Reviewer)
				}
				if mode == "cooperative" {
					f.claim(t, w.Task, token, 200)
				}
			})
		}
	}
}
