//go:build linux || darwin

package ink

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func reviewAPIFixture(t *testing.T, features *ReviewFeatures) (*Service, Repository, Pull) {
	t.Helper()
	repo := Repository{
		Repo: "acme/project", ReviewerLogin: "reviewer", ReviewerCommand: "review-cli", HumanDeveloper: "fallback-human",
		ReviewerRoute: &execution.Route{Provider: "chat", Target: "review", Session: "review-thread"}, Review: features,
	}
	s, err := newFixtureService(t, Config{Repositories: []Repository{repo}}, filepath.Join(t.TempDir(), stateDatabase),
		map[string]execution.Executor{"chat": &historyExecutor{}, "other": &testExecutor{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	pull := Pull{Number: 42, State: "open"}
	pull.Head.SHA = strings.Repeat("a", 40)
	pull.Head.Ref = "feature"
	pull.Head.Repo = &struct {
		FullName string `json:"full_name"`
	}{FullName: repo.Repo}
	return s, repo, pull
}

const reviewOrigin = `{"provider":"chat","target":"dev","session":"dev-thread"}`

func workAPI(s *Service, method, path, body string) *httptest.ResponseRecorder {
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(method, "/v1/work/"+path, strings.NewReader(body)))
	return out
}

func postReview(s *Service, body string) *httptest.ResponseRecorder {
	return workAPI(s, http.MethodPost, "acme/project/42/review", body)
}

func assertWorkResponse(t *testing.T, out *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	if out.Code != status || !strings.Contains(out.Body.String(), message) {
		t.Fatalf("got %d %s, want %d containing %q", out.Code, out.Body, status, message)
	}
}

func observedWork(t *testing.T, s *Service) *Work {
	t.Helper()
	w, err := s.store.loadWork("acme/project#42")
	if err != nil || w == nil {
		t.Fatalf("load work: %v (work %v)", err, w)
	}
	return w
}

func TestReviewLinksOriginWithDefaultReviewer(t *testing.T) {
	s, repo, pull := reviewAPIFixture(t, nil)
	if err := s.observe(repo, pull, nil); err != nil {
		t.Fatal(err)
	}
	assertWorkResponse(t, postReview(s, `{"developer_origin":`+reviewOrigin+`}`), 200, "")
	w := observedWork(t, s)
	wantOrigin := execution.Route{Provider: "chat", Target: "dev", Session: "dev-thread"}
	if !w.Linked || w.Origin == nil || *w.Origin != wantOrigin ||
		!sameAssignee(w.Developer, Assignee{Route: &wantOrigin}) || w.DeveloperOverride != nil ||
		!sameAssignee(w.Reviewer, Assignee{GitHubLogin: "reviewer", GitHubCommand: "review-cli", Route: repo.ReviewerRoute}) ||
		w.ReviewerOverride != nil || w.Task == nil || w.Phase != "review_pending" || w.Task.Delivery != "pending" {
		t.Fatalf("wrong initial review state: %+v", w)
	}
	before := jsonValue(w)
	for _, delivering := range []bool{false, true} {
		s.delivering[key(repo.Repo, 42)] = delivering
		for _, origin := range []string{`{"provider":"chat","target":"other","session":"other-thread"}`, `{"provider":"unknown"}`} {
			out := postReview(s, `{"developer_origin":`+origin+`}`)
			assertWorkResponse(t, out, 200, "")
			if !bytes.Equal(before, bytes.TrimSpace(out.Body.Bytes())) {
				t.Fatalf("origin replay changed work during delivery=%v: %s", delivering, out.Body)
			}
		}
	}
}

func TestReviewRejectsIncompatibleOriginWithDefaultReviewer(t *testing.T) {
	s, repo, pull := reviewAPIFixture(t, &ReviewFeatures{RequireSameChannel: true})
	if err := s.observe(repo, pull, nil); err != nil {
		t.Fatal(err)
	}
	before := jsonValue(observedWork(t, s))
	badOrigin := `{"provider":"other","target":"dev","session":"dev-thread"}`
	assertWorkResponse(t, postReview(s, `{"developer_origin":`+badOrigin+`}`), 400, "same provider")
	if !bytes.Equal(before, jsonValue(observedWork(t, s))) {
		t.Fatal("failed default reviewer validation changed stored work")
	}

	assertWorkResponse(t, postReview(s, `{"developer_origin":`+reviewOrigin+`}`), 200, "")
	w := observedWork(t, s)
	if !w.Linked || w.Origin == nil || w.Origin.Provider != "chat" ||
		w.ReviewerOverride != nil || w.Task == nil || w.Task.Delivery != "pending" {
		t.Fatalf("compatible retry did not use default reviewer and link the developer: %+v", w)
	}
}

func TestReviewLinksOriginWithReviewerOverride(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *ReviewFeatures
		route  string
	}{
		{"matches default", nil, `{"provider":"chat","target":"review","session":"review-thread"}`},
		{"reuse development thread", &ReviewFeatures{ReuseDevelopmentThread: true}, `{"provider":"chat","target":"custom-review"}`},
		{"require same channel", &ReviewFeatures{RequireSameChannel: true}, `{"provider":"chat","target":"custom-review","session":"assigned-thread"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, repo, pull := reviewAPIFixture(t, tc.policy)
			if err := s.observe(repo, pull, nil); err != nil {
				t.Fatal(err)
			}
			payload := `{"github_login":"reviewer","github_command":"review-cli","route":` + tc.route + `,"developer_origin":` + reviewOrigin + `}`
			if tc.policy != nil {
				wrongProvider := strings.Replace(payload, reviewOrigin, `{"provider":"other","target":"dev","session":"dev-thread"}`, 1)
				assertWorkResponse(t, postReview(s, wrongProvider), 400, "same provider")
				if observedWork(t, s).Linked {
					t.Fatal("failed placement validation linked the developer")
				}
			}
			assertWorkResponse(t, postReview(s, payload), 200, "")
			w := observedWork(t, s)
			if !w.Linked || w.Task == nil || w.Phase != "review_pending" || w.ReviewerOverride == nil ||
				w.ReviewerOverride.Route == nil || !sameAssignee(w.Reviewer, *w.ReviewerOverride) {
				t.Fatalf("reviewer override did not create a review task: %+v", w)
			}
			s.delivering[key(repo.Repo, 42)] = true
			out := postReview(s, strings.Replace(payload, reviewOrigin, `{"provider":"other","target":"elsewhere","session":"unrelated"}`, 1))
			assertWorkResponse(t, out, 200, "")
			if !bytes.Equal(jsonValue(w), bytes.TrimSpace(out.Body.Bytes())) {
				t.Fatalf("replay changed review task: %s", out.Body)
			}
			reassign := strings.Replace(payload, `"github_login":"reviewer"`, `"github_login":"replacement"`, 1)
			assertWorkResponse(t, postReview(s, reassign), 409, "delivery in progress")
			s.delivering[key(repo.Repo, 42)] = false
			w.Task.Preparation = &TaskWake{Preparation: "preparing"}
			if err := s.store.saveWork(w); err != nil {
				t.Fatal(err)
			}
			assertWorkResponse(t, postReview(s, `{"github_login":"replacement","route":{"provider":"chat","target":"new-review"}}`),
				409, "allocation is unresolved")
		})
	}
}

func TestReviewExplicitDeveloperLinkAndReplay(t *testing.T) {
	for _, tc := range []struct{ name, developer, replay, conflict string }{
		{"agent", `{"github_login":"dev","github_command":"dev-cli","route":` + reviewOrigin + `}`,
			`{"github_login":"DEV","github_command":"dev-cli","route":` + reviewOrigin + `}`,
			`{"github_login":"dev","route":` + reviewOrigin + `}`},
		{"human", `{"human":true,"github_login":"dev"}`, `{"human":true,"github_login":"DEV"}`, `{"human":true,"github_login":"other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, repo, pull := reviewAPIFixture(t, nil)
			if err := s.observe(repo, pull, nil); err != nil {
				t.Fatal(err)
			}
			assertWorkResponse(t, postReview(s, `{"developer":`+tc.developer+`}`), 200, "")
			w := observedWork(t, s)
			if !w.Linked || w.Task == nil || w.DeveloperOverride == nil || w.Developer.GitHubLogin != "dev" ||
				!sameAssignee(w.Developer, *w.DeveloperOverride) {
				t.Fatalf("explicit developer not saved: %+v", w)
			}
			s.delivering[key(repo.Repo, 42)] = true
			out := postReview(s, `{"developer":`+tc.replay+`}`)
			assertWorkResponse(t, out, 200, "")
			if !bytes.Equal(jsonValue(w), bytes.TrimSpace(out.Body.Bytes())) {
				t.Fatalf("developer replay changed work: %s", out.Body)
			}
			assertWorkResponse(t, postReview(s, `{"developer":`+tc.conflict+`}`), 409, "ink work assign --role developer")
		})
	}
}

func TestReviewRejectsIncompleteInputsWithoutLinking(t *testing.T) {
	s, repo, pull := reviewAPIFixture(t, nil)
	if err := s.observe(repo, pull, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body    string
		status  int
		message string
	}{
		{`{}`, 409, "ink work link"},
		{`{"human":false}`, 400, "execution route is required"},
		{`{"github_login":""}`, 400, "execution route is required"},
		{`{"developer":{"human":true,"github_login":"dev"},"developer_origin":` + reviewOrigin + `}`, 400, "mutually exclusive"},
		{`{"developer":{"role":"developer"}}`, 400, "invalid JSON"},
		{`{"route":{"provider":"chat","target":"review"},"developer_origin":` + reviewOrigin + `}`, 400, "assignee GitHub login"},
		{`{"developer_origin":{"provider":"chat"}}`, 400, "incomplete execution destination"},
		{`{"unexpected":true}`, 400, "invalid JSON"},
	} {
		assertWorkResponse(t, postReview(s, tc.body), tc.status, tc.message)
		if observedWork(t, s).Linked {
			t.Fatalf("invalid input linked work: %s", tc.body)
		}
	}
	// Simulate an existing registration without a reviewer default.
	if _, err := s.store.db.Exec(`UPDATE runtime_config SET payload = json_remove(payload, '$.reviewer_login') WHERE scope = ?`, repo.Repo); err != nil {
		t.Fatal(err)
	}
	assertWorkResponse(t, postReview(s, `{"developer_origin":`+reviewOrigin+`}`), 400, "no reviewer configured")
	if observedWork(t, s).Linked {
		t.Fatal("missing reviewer persisted developer origin")
	}
	assertWorkResponse(t, postReview(s, `{"developer_origin":`+reviewOrigin+`,"human":true,"github_login":"custom"}`), 200, "")
	assertWorkResponse(t, postReview(s, `{}`), 200, `"github_login":"custom"`)
}

func TestWorkWritesObserveMissingPull(t *testing.T) {
	for _, tc := range []struct {
		name, path, body      string
		upstream, want        int
		push, draft, unstable bool
		calls                 int
	}{
		{"review", "acme/project/42/review", `{"developer_origin":` + reviewOrigin + `}`, 200, 200, false, false, false, 3},
		{"link draft", "acme/project/42/link", `{"human":true,"github_login":"dev"}`, 200, 200, false, true, false, 1},
		{"review matches push", "acme/project/42/review", `{}`, 200, 200, true, false, false, 3},
		{"link matches push", "acme/project/42/link", `{"route":` + reviewOrigin + `}`, 200, 200, true, false, false, 3},
		{"missing pull", "acme/project/42/review", `{}`, 404, 404, false, false, false, 1},
		{"github error", "acme/project/42/link", `{"human":true,"github_login":"dev"}`, 500, 502, false, false, false, 1},
		{"unregistered repo", "acme/unknown/42/review", `{}`, 200, 404, false, false, false, 0},
		{"moving head", "acme/project/42/review", `{}`, 200, 409, false, false, true, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, repo, pull := reviewAPIFixture(t, nil)
			pull.Draft = tc.draft
			if tc.push {
				origin := execution.Route{Provider: "chat", Target: "dev", Session: "dev-thread"}
				if err := s.recordPushes([]Push{{Repo: repo.Repo, Ref: pull.Head.Ref, SHA: pull.Head.SHA, Route: origin}}, s.now()); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			s.up.github = "https://stub.invalid"
			s.up.http = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				out := httptest.NewRecorder()
				switch {
				case tc.upstream != 200:
					reply(out, tc.upstream, "private upstream detail")
				case r.URL.Path == "/repos/acme/project/pulls/42/reviews":
					reply(out, 200, []Review{reviewFor(7, pull.Head.SHA, "reviewer", "APPROVED")})
				case r.URL.Path == "/repos/acme/project/pulls/42":
					snapshot := pull
					if tc.unstable && calls%3 == 0 {
						snapshot.Head.SHA = strings.Repeat("b", 40)
					}
					reply(out, 200, snapshot)
				default:
					t.Errorf("unexpected upstream request %s", r.URL.Path)
					out.WriteHeader(404)
				}
				return out.Result(), nil
			})}
			assertWorkResponse(t, workAPI(s, http.MethodGet, "acme/project/42", ""), 404, "not observed yet")
			if calls != 0 {
				t.Fatal("GET contacted GitHub")
			}
			out := workAPI(s, http.MethodPost, tc.path, tc.body)
			assertWorkResponse(t, out, tc.want, "")
			if calls != tc.calls || strings.Contains(out.Body.String(), "private upstream detail") {
				t.Fatalf("unexpected observation requests or response: %d calls, %s", calls, out.Body)
			}
			if tc.want == 200 {
				w := observedWork(t, s)
				if !w.Linked || (tc.push && (w.Origin == nil || w.DeveloperOverride != nil)) ||
					(!tc.draft && (len(w.Reviews) != 1 || w.Phase != "approved")) ||
					(tc.draft && w.Phase != "draft") {
					t.Fatalf("wrong observed work: %+v", w)
				}
			}
		})
	}
}

func TestWorkWritesWaitForObservationAndRespectCancellation(t *testing.T) {
	s, repo, pull := reviewAPIFixture(t, nil)
	pull.Draft = true
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s.up.github = "https://stub.invalid"
	s.up.http = &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		out := httptest.NewRecorder()
		reply(out, 200, pull)
		return out.Result(), nil
	})}
	polled := make(chan error, 1)
	go func() { polled <- s.pollPull(context.Background(), pollJob{repo: repo, number: 42, observe: true}) }()
	<-started
	results := make(chan *httptest.ResponseRecorder, 2)
	go func() { results <- postReview(s, `{"developer":{"human":true,"github_login":"dev"}}`) }()
	go func() {
		results <- workAPI(s, http.MethodPost, "acme/project/42/link", `{"human":true,"github_login":"dev"}`)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	err := s.ensureObservedPull(ctx, repo.Repo, 42)
	close(release)
	if err != context.DeadlineExceeded {
		t.Errorf("waiting for PR lock returned %v", err)
	}
	if err := <-polled; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		assertWorkResponse(t, <-results, 200, "")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("waiters read GitHub again: %d calls", got)
	}
}

func TestOnDemandObservationRespectsPollGate(t *testing.T) {
	for _, tc := range []Config{{ConfigOnly: true}, {PollGate: "missing-test-gate"}} {
		t.Run(fmt.Sprint(tc.ConfigOnly), func(t *testing.T) {
			s, _, _ := reviewAPIFixture(t, nil)
			s.config.ConfigOnly, s.config.PollGate = tc.ConfigOnly, tc.PollGate
			assertWorkResponse(t, postReview(s, `{}`), 503, "deployment verification")
			assertWorkResponse(t, workAPI(s, http.MethodPost, "acme/project/42/link", `{"human":true,"github_login":"dev"}`),
				503, "deployment verification")
		})
	}
}
