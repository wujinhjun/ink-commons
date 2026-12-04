//go:build linux || darwin

package ink

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/execution/adaptertest"
	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
)

type historyExecutor struct {
	testExecutor
	calls  int
	source execution.Route
	before string
	cutoff string
	onRead func()
}

func (e *historyExecutor) ReadConversation(_ context.Context, r execution.Route, d execution.Delivery, before string) (execution.ConversationPage, error) {
	e.calls++
	e.source = r
	e.before, e.cutoff = before, d.ContextBefore
	if e.onRead != nil {
		e.onRead()
	}
	return execution.ConversationPage{TaskID: d.TaskID, SHA: d.SHA, ReviewBefore: d.ContextBefore, Session: r.Session, Before: before, Messages: []execution.ConversationMessage{{ID: "100", Timestamp: "2025-01-01T00:00:00Z", Content: "original user requirement"}}}, nil
}

func (e *historyExecutor) ResolveReviewPlacement(_ context.Context, _ execution.Route, d execution.Delivery) (*execution.ReviewPlacement, error) {
	p := &execution.ReviewPlacement{Parent: "77", SourceParent: "77"}
	if d.ReuseDevelopmentThread {
		p.Session = d.Source.Session
	}
	return p, nil
}

func (e *historyExecutor) PrepareAllocation(ctx context.Context, r execution.Route, d execution.Delivery, _ execution.ConversationAllocation, _ string) (string, error) {
	return e.Prepare(ctx, r, d)
}

func reviewContextFixture(t *testing.T, enabled bool, e execution.Executor) (*Service, Repository, Pull) {
	t.Helper()
	repo := Repository{Repo: "acme/project", ReviewerLogin: "reviewer", ReviewerRoute: &execution.Route{Provider: "chat", Target: "reviewer"}, Review: &ReviewFeatures{ReuseDevelopmentThread: true, Context: ReviewContextFeatures{ThreadHistory: enabled}}}
	s, err := newFixtureService(t, Config{Repositories: []Repository{repo}}, filepath.Join(t.TempDir(), stateDatabase), map[string]execution.Executor{"chat": e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p := Pull{Number: 42, State: "open", URL: "https://github.com/acme/project/pull/42"}
	p.Head.SHA = strings.Repeat("a", 40)
	w := &Work{Repo: repo.Repo, Pull: p, Linked: true, Developer: Assignee{Route: &execution.Route{Provider: "chat", Target: "developer", Session: "session:123"}}, Reviewer: Assignee{GitHubLogin: "reviewer", Route: repo.ReviewerRoute}}
	w.Origin = cloneRoute(w.Developer.Route)
	st, err := loadFixture(s.store)
	if err != nil {
		t.Fatal(err)
	}
	st.Work[key(repo.Repo, p.Number)] = w
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	if err := s.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	return s, repo, p
}

func contextRequest(t *testing.T, s *Service, query string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/v1/work/acme/project/42/context?"+query, nil))
	return w
}

func TestReviewContextGateSHAAndBoundSource(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var calls int
		var request httpagent.Request
		e := adaptertest.New(t, func(_ context.Context, req httpagent.Request) (httpagent.Response, error) {
			calls++
			request = req
			if req.Operation != "conversation_context" {
				t.Errorf("unexpected operation %q", req.Operation)
				return httpagent.Response{}, httpagent.Problem(http.StatusNotImplemented)
			}
			return httpagent.Response{Conversation: &execution.ConversationPage{
				TaskID: req.Task.TaskID, SHA: req.Task.SHA, ReviewBefore: req.Task.ContextBefore,
				Session: req.Route.Session, Before: req.Before,
				Messages: []execution.ConversationMessage{{ID: "100", Timestamp: "2025-01-01T00:00:00Z", Content: "original user requirement"}},
			}}, nil
		}, false, "conversation_context")
		s, repo, p := reviewContextFixture(t, enabled, e)
		res := contextRequest(t, s, "sha="+p.Head.SHA+"&session=session:999")
		if !enabled {
			if res.Code != 403 || calls != 0 {
				t.Fatalf("disabled history was read: %d", res.Code)
			}
			continue
		}
		if res.Code != 200 || request.Route.Session != "session:123" || !strings.Contains(res.Body.String(), "original user requirement") {
			t.Fatalf("incorrect source/context: %d %s", res.Code, res.Body)
		}
		w := notificationWork(t, s, repo, p)
		want := reviewHistoryBefore(w.Task.CreatedAt)
		if request.Task.ContextBefore != want || request.Before != "" {
			t.Fatalf("cutoff %s != %s", request.Task.ContextBefore, want)
		}
		d := deliveryFor(w, w.Task, "attempt", 1)
		if d.ContextBefore != want || !d.ReuseDevelopmentThread {
			t.Fatal("feature/boundary not handed to reviewer")
		}
		beforeCalls := calls
		res = contextRequest(t, s, "sha="+strings.Repeat("b", 40))
		if res.Code != 409 || calls != beforeCalls {
			t.Fatal("old SHA could read history")
		}
		res = contextRequest(t, s, "sha="+p.Head.SHA+"&before="+strings.Repeat("x", 513))
		if res.Code != 400 || calls != beforeCalls {
			t.Fatal("oversized cursor reached adapter")
		}
		res = contextRequest(t, s, "sha="+p.Head.SHA+"&before=101")
		if res.Code != 200 || request.Before != "101" {
			t.Fatal("older-page pagination failed")
		}
	}
}

func TestReviewContextRejectsRetiredTaskAndConcurrentReassignment(t *testing.T) {
	e := &historyExecutor{}
	s, repo, p := reviewContextFixture(t, true, e)
	e.onRead = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		st, err := loadFixture(s.store)
		if err != nil {
			t.Fatal(err)
		}
		w := st.Work[key(repo.Repo, p.Number)]
		w.Reviewer = Assignee{GitHubLogin: "human"}
		w.replaceTask(nil)
		w.derive(time.Now())
		if err := saveFixture(s.store, st); err != nil {
			t.Fatal(err)
		}
	}
	res := contextRequest(t, s, "sha="+p.Head.SHA)
	if res.Code != 409 || strings.Contains(res.Body.String(), "original user requirement") {
		t.Fatal("returned history after task changed")
	}
	e.onRead = nil
	p.State = "closed"
	if err := s.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	calls := e.calls
	res = contextRequest(t, s, "sha="+p.Head.SHA)
	if res.Code != 409 || e.calls != calls {
		t.Fatal("closed PR accessed history")
	}
}

func TestReviewFeaturesRefreshForNewSHAAndPersistBoundary(t *testing.T) {
	e := &historyExecutor{}
	s, repo, p := reviewContextFixture(t, false, e)
	w := notificationWork(t, s, repo, p)
	cutoff := reviewHistoryBefore(w.Task.CreatedAt)
	if cutoff == "" || cutoff != reviewHistoryBefore(w.Task.CreatedAt.In(time.FixedZone("other", -5*3600))) {
		t.Fatal("unstable cutoff")
	}
	st, _ := loadFixture(s.store)
	w = st.Work[key(repo.Repo, p.Number)]
	w.Task.Runs = []Attempt{{ID: "old", State: "succeeded"}}
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	repo.Review = &ReviewFeatures{Context: ReviewContextFeatures{ThreadHistory: true}}
	setRepositoryConfigForTest(t, s, repo)
	p.Head.SHA = strings.Repeat("b", 40)
	if err := s.observe(repo, p, nil); err != nil {
		t.Fatal(err)
	}
	w = notificationWork(t, s, repo, p)
	if !w.Review.Context.ThreadHistory || deliveryFor(w, w.Task, "new", 1).ContextBefore == "" {
		t.Fatal("new task retained stale feature settings")
	}
	st, _ = loadFixture(s.store)
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	w = notificationWork(t, s, repo, p)
	if deliveryFor(w, w.Task, "new", 1).ContextBefore != reviewHistoryBefore(w.Task.CreatedAt) {
		t.Fatal("boundary changed after storage round trip")
	}
}

func TestDispatchReviewReusesThreadAndProvidesContextCommand(t *testing.T) {
	var destination httpagent.Request
	e := adaptertest.New(t, func(_ context.Context, req httpagent.Request) (httpagent.Response, error) {
		switch req.Operation {
		case "placement":
			if req.Task.Source == nil || req.Task.Source.Session != "session:123" || !req.Task.ReuseDevelopmentThread {
				t.Errorf("wrong reuse source: %+v", req.Task)
			}
			return httpagent.Response{Placement: &execution.ReviewPlacement{Session: "session:123", Parent: "77", SourceParent: "77"}}, nil
		case "deliver":
			destination = req
			return httpagent.Response{Status: "accepted"}, nil
		default:
			t.Errorf("unexpected operation %q", req.Operation)
			return httpagent.Response{}, httpagent.Problem(http.StatusNotImplemented)
		}
	}, false, "placement", "deliver", "conversation_context")
	s, repo, p := reviewContextFixture(t, true, e)
	if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
		t.Fatal(err)
	}
	w := notificationWork(t, s, repo, p)
	if destination.Route.Target != "reviewer" || destination.Route.Session != "session:123" ||
		destination.Protocol == nil || destination.Protocol.Commands == nil ||
		!strings.Contains(destination.Protocol.Commands.ContextCommand, "ink context --sha "+p.Head.SHA) || w.Reviewer.Route.Session != "session:123" || w.Task.Delivery != "accepted" {
		t.Fatalf("dispatch: %+v, %+v", destination, w.Task)
	}
}

func TestReviewContextAttemptCannotFollowNewDeveloperSource(t *testing.T) {
	e := &historyExecutor{}
	s, repo, p := reviewContextFixture(t, true, e)
	st, err := loadFixture(s.store)
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work[key(repo.Repo, p.Number)]
	request := deliveryFor(w, w.Task, "attempt", 1)
	w.Task.Runs = []Attempt{{ID: "attempt", State: "accepted", Request: request}}
	w.Developer.Route = &execution.Route{Provider: "chat", Target: "developer", Session: "session:456"}
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	res := contextRequest(t, s, "sha="+p.Head.SHA)
	if res.Code != 409 || e.calls != 0 {
		t.Fatal("old attempt followed newly assigned developer conversation")
	}
}

func TestReviewContextDisabledDuringReadReturnsNoMessages(t *testing.T) {
	e := &historyExecutor{}
	s, repo, p := reviewContextFixture(t, true, e)
	e.onRead = func() {
		s.mu.Lock()
		repo.Review = &ReviewFeatures{}
		setRepositoryConfigForTest(t, s, repo)
		s.mu.Unlock()
	}
	res := contextRequest(t, s, "sha="+p.Head.SHA)
	if res.Code != 409 || strings.Contains(res.Body.String(), "original user requirement") {
		t.Fatal("context returned after gate disabled")
	}
}

func TestRegistrationReviewDefaultCanBeExplicitlyDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), stateDatabase)
	cfg := Config{RepositoryDefaults: Repository{ReviewerLogin: "reviewer", Review: &ReviewFeatures{ReuseDevelopmentThread: true, Context: ReviewContextFeatures{ThreadHistory: true}}}}
	s, err := newFixtureService(t, cfg, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.up.http.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		reply(w, 200, []Pull{})
		return w.Result(), nil
	})
	for _, body := range []string{`{"repo":"acme/inherit"}`, `{"repo":"acme/disabled","review":{}}`} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/v1/repositories", strings.NewReader(body)))
		if w.Code != 201 {
			t.Fatalf("registration: %d %s", w.Code, w.Body)
		}
	}
	s.Close()
	s2, err := NewService(cfg, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	for _, r := range s2.repositories() {
		if r.Review == nil {
			t.Fatal("review settings were not persisted")
		}
		enabled := r.Repo == "acme/inherit"
		if r.Review.ReuseDevelopmentThread != enabled || r.Review.Context.ThreadHistory != enabled {
			t.Fatalf("default override lost: %+v", r)
		}
	}
}

func TestAutomaticReviewWithHistoryMissingSourceDoesNotStartAttempt(t *testing.T) {
	e := &historyExecutor{}
	s, repo, p := reviewContextFixture(t, true, e)
	st, err := loadFixture(s.store)
	if err != nil {
		t.Fatal(err)
	}
	w := st.Work[key(repo.Repo, p.Number)]
	w.Developer = Assignee{GitHubLogin: "human"}
	w.Origin = nil
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
		t.Fatal(err)
	}
	w = notificationWork(t, s, repo, p)
	if len(w.Task.Runs) != 0 || w.Task.Attempts != 0 || w.Task.Delivery != "pending" || w.Task.Error == "" || w.Workflow.State != "needs_attention" || e.prepared != 0 || len(e.deliveries) != 0 {
		t.Fatalf("missing history source started an execution: %+v", w.Task)
	}
	// Once the operator supplies the proper source, the first real attempt can
	// proceed without a fake unknown run or manual stop confirmation.
	st, err = loadFixture(s.store)
	if err != nil {
		t.Fatal(err)
	}
	work := st.Work[key(repo.Repo, p.Number)]
	work.Developer.Route = &execution.Route{Provider: "chat", Target: "developer", Session: "session:123"}
	work.DeveloperOverride = cloneAssignee(work.Developer)
	if err := saveFixture(s.store, st); err != nil {
		t.Fatal(err)
	}
	if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
		t.Fatal(err)
	}
	w = notificationWork(t, s, repo, p)
	if w.Task.Attempts != 1 || w.Task.Delivery != "accepted" || w.Task.Error != "" || len(e.deliveries) != 1 {
		t.Fatal("correcting source did not resume the first attempt")
	}
	for _, a := range w.Alerts {
		if a.Code == "review_preparation_invalid" && a.Active {
			t.Fatal("resolved source alert remains active")
		}
	}
}

func TestReviewPreparationFailuresDoNotReserveAttempts(t *testing.T) {
	for _, scenario := range []string{"reuse only missing source", "reuse only same project", "reuse only invalid source", "history with existing session missing source", "history with explicit parent missing source"} {
		t.Run(scenario, func(t *testing.T) {
			networkCalls := 0
			e := adaptertest.New(t, func(_ context.Context, req httpagent.Request) (httpagent.Response, error) {
				networkCalls++
				switch req.Operation {
				case "placement":
					if req.Task.Source != nil && req.Task.Source.Session == "invalid" {
						return httpagent.Response{}, httpagent.Problem(http.StatusBadRequest)
					}
					return httpagent.Response{Placement: &execution.ReviewPlacement{Session: "session:123", Parent: "77", SourceParent: "77"}}, nil
				case "deliver":
					return httpagent.Response{Status: "accepted"}, nil
				default:
					t.Errorf("unexpected operation %q", req.Operation)
					return httpagent.Response{}, httpagent.Problem(http.StatusNotImplemented)
				}
			}, false, "placement", "deliver", "conversation_context")
			history := strings.HasPrefix(scenario, "history")
			s, repo, p := reviewContextFixture(t, history, e)
			st, _ := loadFixture(s.store)
			w := st.Work[key(repo.Repo, p.Number)]
			switch scenario {
			case "reuse only same project":
				w.Developer.Route.Target = "reviewer"
			case "reuse only invalid source":
				w.Developer.Route.Session = "invalid"
			default:
				w.Developer = Assignee{GitHubLogin: "human"}
				w.Origin = nil
			}
			if strings.Contains(scenario, "existing session") {
				w.Reviewer.Route.Session = "session:999"
			}
			if strings.Contains(scenario, "explicit parent") {
				w.Reviewer.Route.Parent = "88"
			}
			w.ReviewerOverride = cloneAssignee(w.Reviewer)
			w.DeveloperOverride = cloneAssignee(w.Developer)
			if err := saveFixture(s.store, st); err != nil {
				t.Fatal(err)
			}
			if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
				t.Fatal(err)
			}
			w = notificationWork(t, s, repo, p)
			wantPreflightCalls := 0
			if scenario == "reuse only invalid source" {
				wantPreflightCalls = 1 // Only the adapter can reject an opaque session.
			}
			if networkCalls != wantPreflightCalls || len(w.Task.Runs) != 0 || w.Task.Attempts != 0 || w.Task.Delivery != "pending" || w.Workflow.State != "needs_attention" {
				t.Fatalf("preparation failure started an attempt: %+v", w.Task)
			}
			st, _ = loadFixture(s.store)
			w = st.Work[key(repo.Repo, p.Number)]
			w.Developer.Route = &execution.Route{Provider: "chat", Target: "developer", Session: "session:123"}
			w.Reviewer.Route = &execution.Route{Provider: "chat", Target: "reviewer"}
			w.ReviewerOverride = cloneAssignee(w.Reviewer)
			w.DeveloperOverride = cloneAssignee(w.Developer)
			if err := saveFixture(s.store, st); err != nil {
				t.Fatal(err)
			}
			if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
				t.Fatal(err)
			}
			w = notificationWork(t, s, repo, p)
			if networkCalls != wantPreflightCalls+2 || w.Task.Attempts != 1 || w.Task.Delivery != "accepted" {
				t.Fatal("corrected preparation did not start its first attempt")
			}
		})
	}
}

func TestReuseOnlyExplicitPlacementAllowsMissingDevelopmentSource(t *testing.T) {
	for _, placement := range []string{"session", "parent"} {
		t.Run(placement, func(t *testing.T) {
			calls := 0
			e := adaptertest.New(t, func(_ context.Context, req httpagent.Request) (httpagent.Response, error) {
				calls++
				switch req.Operation {
				case "placement":
					if req.Route.Parent != "88" || req.Task.Source != nil {
						t.Errorf("wrong explicit placement: %+v, source %+v", req.Route, req.Task.Source)
					}
					return httpagent.Response{Placement: &execution.ReviewPlacement{Parent: "88"}}, nil
				case "prepare":
					if req.Route.Parent != "88" || req.Mode != "create" || req.Allocation == nil {
						t.Errorf("wrong explicit allocation: %+v", req)
					}
					return httpagent.Response{Session: "session:999"}, nil
				case "deliver":
					return httpagent.Response{Status: "accepted"}, nil
				default:
					t.Errorf("unexpected operation %q", req.Operation)
					return httpagent.Response{}, httpagent.Problem(http.StatusNotImplemented)
				}
			}, false, "placement", "prepare", "deliver")
			s, repo, p := reviewContextFixture(t, false, e)
			st, _ := loadFixture(s.store)
			w := st.Work[key(repo.Repo, p.Number)]
			w.Developer = Assignee{GitHubLogin: "human"}
			w.Origin = nil
			if placement == "session" {
				w.Reviewer.Route.Session = "session:999"
			} else {
				w.Reviewer.Route.Parent = "88"
			}
			w.ReviewerOverride = cloneAssignee(w.Reviewer)
			w.DeveloperOverride = cloneAssignee(w.Developer)
			if err := saveFixture(s.store, st); err != nil {
				t.Fatal(err)
			}
			if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
				t.Fatal(err)
			}
			w = notificationWork(t, s, repo, p)
			wantCalls := 1
			if placement == "parent" {
				wantCalls = 3
			}
			if calls != wantCalls || w.Task.Attempts != 1 || w.Task.Delivery != "accepted" {
				t.Fatalf("explicit placement was incorrectly blocked: %+v", w.Task)
			}
		})
	}
}

type historyWakeExecutor struct {
	historyExecutor
	wakes int
}

func (e *historyWakeExecutor) WakeTask(_ context.Context, _ execution.Route, _ execution.Delivery) error {
	e.wakes++
	return nil
}

func cooperativeContextFixture(t *testing.T, enabled bool, claim bool) (*Service, Repository, Pull, *historyWakeExecutor) {
	t.Helper()
	e := &historyWakeExecutor{}
	s, repo, p := reviewContextFixture(t, enabled, e)
	configAPI(t, s, "POST", repo.Repo, "task_mode", `"cooperative"`, 200)
	if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
		t.Fatal(err)
	}
	work := notificationWork(t, s, repo, p)
	if e.wakes != 1 || work.Task.ConfigSnapshot == nil || work.Task.Handoff == nil || len(work.Task.Runs) != 0 {
		t.Fatal("fixture did not freeze a cooperative wake")
	}
	if claim {
		input := map[string]any{"token": claimA, "route": work.Task.Handoff.Assignee.Route}
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/v1/tasks/"+work.Task.ID+"/claim", strings.NewReader(string(body))))
		if out.Code != 200 {
			t.Fatal(out.Code, out.Body)
		}
	}
	return s, repo, p, e
}

func reassignContextDeveloper(t *testing.T, s *Service) {
	t.Helper()
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/v1/work/acme/project/42/assign", strings.NewReader(`{"role":"developer","github_login":"replacement","route":{"provider":"chat","target":"developer","session":"session:999"}}`)))
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
}

func TestCooperativeContextCannotEnableHistoryAfterDispatch(t *testing.T) {
	for _, claim := range []bool{false, true} {
		for _, initial := range []string{"null", `{"context":{"thread_history":false}}`} {
			t.Run(fmt.Sprintf("claimed=%v/initial=%s", claim, initial), func(t *testing.T) {
				e := &historyWakeExecutor{}
				s, repo, p := reviewContextFixture(t, false, e)
				configAPI(t, s, "POST", repo.Repo, "review", initial, 200)
				configAPI(t, s, "POST", repo.Repo, "task_mode", `"cooperative"`, 200)
				if err := s.dispatch(context.Background(), repo, p.Number); err != nil {
					t.Fatal(err)
				}
				work := notificationWork(t, s, repo, p)
				if e.wakes != 1 || work.Task.ConfigSnapshot == nil {
					t.Fatal("wake was not frozen")
				}
				if claim {
					body, _ := json.Marshal(map[string]any{"token": claimA, "route": work.Task.Handoff.Assignee.Route})
					out := httptest.NewRecorder()
					s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/v1/tasks/"+work.Task.ID+"/claim", strings.NewReader(string(body))))
					if out.Code != 200 {
						t.Fatal(out.Code, out.Body)
					}
				}
				configAPI(t, s, "POST", repo.Repo, "review", `{"context":{"thread_history":true}}`, 200)
				res := contextRequest(t, s, "sha="+p.Head.SHA)
				if res.Code != 403 || e.calls != 0 {
					t.Fatalf("live enable broadened frozen task permission: %d %s calls=%d", res.Code, res.Body, e.calls)
				}
			})
		}
	}
}

func TestCooperativeContextKeepsSnapshotSourceAfterDeveloperReassignment(t *testing.T) {
	for _, claim := range []bool{false, true} {
		for _, duringRead := range []bool{false, true} {
			t.Run(fmt.Sprintf("claimed=%v/duringRead=%v", claim, duringRead), func(t *testing.T) {
				s, repo, p, e := cooperativeContextFixture(t, true, claim)
				original := notificationWork(t, s, repo, p).Task
				if duringRead {
					e.onRead = func() { reassignContextDeveloper(t, s) }
				} else {
					reassignContextDeveloper(t, s)
				}
				res := contextRequest(t, s, "sha="+p.Head.SHA)
				if res.Code != 200 || e.calls != 1 || e.source.Session != "session:123" {
					t.Fatalf("frozen context changed source: %d %s source=%+v", res.Code, res.Body, e.source)
				}
				work := notificationWork(t, s, repo, p)
				if work.Task.ID != original.ID || work.Developer.Route.Session != "session:999" || deliveryFor(work, work.Task, "", 0).Source.Session != "session:123" {
					t.Fatal("fixture did not preserve the reviewer task and frozen delivery")
				}
			})
		}
	}
}

func TestCooperativeContextRevalidatesFrozenBindingAfterRead(t *testing.T) {
	for _, change := range []string{"snapshot-policy", "snapshot-source", "live-disable"} {
		t.Run(change, func(t *testing.T) {
			s, repo, p, e := cooperativeContextFixture(t, true, true)
			e.onRead = func() {
				if change == "live-disable" {
					configAPI(t, s, "POST", repo.Repo, "review", `null`, 200)
					return
				}
				s.mu.Lock()
				defer s.mu.Unlock()
				st, err := loadFixture(s.store)
				if err != nil {
					t.Fatal(err)
				}
				snapshot := st.Work[key(repo.Repo, p.Number)].Task.ConfigSnapshot
				if change == "snapshot-policy" {
					snapshot.Repository.Review.Context.ThreadHistory = false
				} else {
					snapshot.Source.Session = "session:999"
				}
				if err := saveFixture(s.store, st); err != nil {
					t.Fatal(err)
				}
			}
			res := contextRequest(t, s, "sha="+p.Head.SHA)
			if res.Code != 409 || strings.Contains(res.Body.String(), "original user requirement") {
				t.Fatalf("returned context after binding changed: %d %s", res.Code, res.Body)
			}
		})
	}
}
