//go:build linux || darwin

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

const workFixture = `{
	"repo":"acme/project","phase":"review_pending","task_mode":"cooperative",
	"workflow":{"state":"needs_attention","reason":"PRIVATE_RAW"},
	"pull_request":{"number":42,"title":"Fix code","updated_at":"2026-06-04T12:00:00Z","html_url":"https://PRIVATE_RAW","head":{"sha":"two","ref":"fix"},"base":{"ref":"main"}},
	"origin":{"session":"PRIVATE_RAW"},
	"developer":{"github_login":"dev","github_command":"/PRIVATE_RAW","route":{"provider":"chat","target":"dev","session":"PRIVATE_RAW","parent":"PRIVATE_RAW"}},
	"reviewer":{"github_login":"reviewer","github_command":"/PRIVATE_RAW"},
	"execution_history":[{"role":"developer","sha":"one","review_id":4,"task_id":"dev-1","created_at":"2026-06-02T12:00:00Z","delivery":"accepted","runs":[{"state":"succeeded","number":1,"created_at":"2026-06-02T12:01:00Z","request":{"secret":"PRIVATE_RAW"}}]}],
	"task":{"role":"reviewer","sha":"two","task_id":"review-2","created_at":"2026-06-03T12:00:00Z","error":"PRIVATE_RAW",
		"handoff":{"state":"blocked","claim_hash":"PRIVATE_RAW","verification":"PRIVATE_RAW","claimed_at":"2026-06-03T13:05:00Z","submitted_at":"2026-06-03T13:10:00Z",
			"wake":{"attempts":2,"accepted_at":"2026-06-03T13:00:00Z","route":{"provider":"chat","target":"https://PRIVATE_RAW","session":"PRIVATE_RAW"},"request":{"secret":"PRIVATE_RAW"}}}},
	"reviews":[{"id":9,"state":"APPROVED","commit_id":"two","submitted_at":"2026-06-04T12:00:00Z","user":{"login":"reviewer"}},{"id":4,"state":"CHANGES_REQUESTED","commit_id":"one","submitted_at":"2026-06-01T12:00:00Z"}],
	"auto_merges":[{"state":"blocked","method":"squash","sha":"two","review_id":9,"updated_at":"2026-06-04T13:00:00Z","reason":"PRIVATE_RAW"}],
	"notifications":[{"state":"acknowledged","event":"review_approved","sha":"two","review_id":9,"started_at":"2026-06-04T12:30:00Z","route":{"session":"PRIVATE_RAW"}}],
	"post_approval":[{"state":"failed","sha":"two","review_id":9,"started_at":"2026-06-04T14:00:00Z","hook":{"command":["/PRIVATE_RAW"]},"error":"PRIVATE_RAW"}],
	"alerts":[{"code":"handoff_blocked","sha":"review-2","message":"PRIVATE_RAW","active":true,"created_at":"2026-06-03T14:00:00Z"}]
}`

func mockSocket(t *testing.T, handler http.Handler) string {
	t.Helper()
	// macOS sockaddr_un limits the socket path to about 100 bytes.
	dir, err := os.MkdirTemp("/tmp", "ink-web-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "ink.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-done
	})
	return path
}

func fixtureHandler(t *testing.T, selfChecks *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != "GET" {
			t.Errorf("unexpected daemon method %s", r.Method)
		}
		switch r.URL.Path {
		case "/healthz":
			fmt.Fprint(w, `{"status":"ok","gate":"open","last_poll":"2026-06-04T15:00:00Z","last_github_ok":"2026-06-04T15:00:00Z","unknown":"PRIVATE_RAW"}`)
		case "/v1/runtime":
			fmt.Fprint(w, `{"version":"v0.1","poll_seconds":60,"providers":[{"name":"chat","capabilities":["wake"],"url":"PRIVATE_RAW","token":"PRIVATE_RAW","token_env":"PRIVATE_RAW"}]}`)
		case "/v1/work":
			fmt.Fprintf(w, `[%s,
				{"repo":"acme/project","pull_request":{"number":1,"updated_at":"2026-07-18T10:00:00Z"},"phase":"review_pending"},
				{"repo":"acme/project","pull_request":{"number":2,"updated_at":"2026-07-19T10:00:00Z"},"phase":"review_pending"},
				{"repo":"acme/project","pull_request":{"number":3},"phase":"changes_requested"},
				{"repo":"acme/project","pull_request":{"number":4},"phase":"approved","merge_conflict":{"since":"2026-07-19T10:00:00Z"}},
				{"repo":"acme/project","pull_request":{"number":5},"phase":"approved"},
				{"repo":"acme/project","pull_request":{"number":6},"phase":"draft"},
				{"repo":"acme/project","pull_request":{"number":7},"phase":"unclaimed"},
				{"repo":"acme/project","pull_request":{"number":8},"phase":"merged"},
				{"repo":"acme/project","pull_request":{"number":9},"phase":"closed"}
			]`, workFixture)
		case "/v1/work/acme/project/42":
			fmt.Fprint(w, workFixture)
		case "/v1/work/acme/project/404":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"PRIVATE_RAW"}`)
		case "/v1/repositories":
			fmt.Fprint(w, `[{"repo":"acme/project","reviewer_login":"reviewer","reviewer_command":"/PRIVATE_RAW","auto_merge":{"enabled":true,"token":"PRIVATE_RAW"}}]`)
		case "/v1/config":
			if r.URL.Query().Get("effective") == "true" && r.URL.Query().Get("repo") != "acme/project" {
				t.Errorf("unexpected config query %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"revision":2,"values":{"reviewer_login":"reviewer","reviewer_command":"/PRIVATE_RAW","reviewer_route":{"provider":"chat","target":"dev","session":"PRIVATE_RAW"},"post_approval":{"command":["/PRIVATE_RAW"],"timeout_seconds":5},"task_blocked":null,"execution.result_seconds":3,"url":"PRIVATE_RAW"},"sources":{"reviewer_login":"global","url":"PRIVATE_RAW"}}`)
		case "/v1/workspaces":
			if r.URL.RawQuery != "" {
				t.Errorf("unexpected workspace query %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"full_slots":2,"allocations":[{"id":"alloc","repository":"acme/project","kind":"full","state":"active","task_id":"review-2","source":"/PRIVATE_RAW","git_common_dir":"/PRIVATE_RAW","path":"/PRIVATE_RAW","owner":{"provider":"chat","target":"dev","session":"PRIVATE_RAW"}}]}`)
		case "/v1/pushes":
			if r.URL.Query().Get("repo") != "acme/project" {
				t.Errorf("unexpected pushes query %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `[{"repo":"acme/project","ref":"fix","sha":"two","at":"2026-06-04T12:00:00Z","route":{"provider":"chat","target":"dev","session":"PRIVATE_RAW"}}]`)
		case "/v1/self-check":
			if selfChecks.Add(1) == 1 {
				fmt.Fprint(w, `{"status":"ok"}`)
				return
			}
			w.WriteHeader(503)
			fmt.Fprint(w, `{"error":"/PRIVATE_RAW","repository":"acme/project"}`)
		default:
			t.Errorf("unexpected daemon path %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}
}

func dashboard(t *testing.T, options Options) *Server {
	t.Helper()
	server, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.client.CloseIdleConnections)
	return server
}

func request(t *testing.T, h http.Handler, method, path, etag string, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1"+path, nil)
	if etag != "" {
		r.Header.Set("If-None-Match", etag)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, status, w.Body)
	}
	if strings.Contains(w.Body.String(), "PRIVATE_RAW") {
		t.Fatalf("%s leaked private daemon data: %s", path, w.Body)
	}
	return w
}

func responseData[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var response struct {
		Reachable bool `json:"daemon_reachable"`
		Data      T    `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || !response.Reachable {
		t.Fatalf("invalid dashboard response: %s (%v)", w.Body, err)
	}
	return response.Data
}

func TestDashboardSocketProjection(t *testing.T) {
	var selfChecks atomic.Int32
	socket := mockSocket(t, fixtureHandler(t, &selfChecks))
	s := dashboard(t, Options{Socket: socket, Version: "v1.0", Revision: "revision", Assets: fstest.MapFS{
		"index.html":    {Data: []byte("<title>Ink Commons</title>")},
		"assets/ink.js": {Data: []byte("export {};")},
	}})
	for _, path := range []string{"/", "/assets/ink.js"} {
		request(t, s, "GET", path, "", 200)
	}
	meta := request(t, s, "GET", "/api/v1/meta", "", 200)
	for _, value := range []string{`"auth_required":false`, `"authenticated":true`, `"writable":false`, `"daemon_reachable":true`, `"web_version":"v1.0"`} {
		if !strings.Contains(meta.Body.String(), value) {
			t.Fatal(meta.Body)
		}
	}
	request(t, s, "HEAD", "/api/v1/meta", meta.Header().Get("ETag"), 304)
	overview := request(t, s, "GET", "/api/v1/overview", "", 200)
	board := responseData[overviewView](t, overview)
	want := map[string]int{"attention": 1, "review": 2, "dev": 2, "merge": 1, "inactive": 4}
	if !reflect.DeepEqual(board.Counts, want) || board.Work[0].Number != 42 || board.Work[1].Number != 4 || board.Work[2].Number != 2 || board.Work[3].Number != 1 ||
		board.Health.Gate != "open" || board.Runtime.Version != "v0.1" || len(board.Repositories) != 1 {
		t.Fatalf("wrong overview: %s", overview.Body)
	}
	if overview.Header().Get("Cache-Control") != "no-store" || overview.Header().Get("X-Frame-Options") != "DENY" ||
		overview.Header().Get("Content-Security-Policy") == "" || overview.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal(overview.Header())
	}
	path := "/api/v1/work/acme/project/42"
	out := request(t, s, "GET", path, "", 200)
	detail := responseData[workDetail](t, out)
	if len(detail.Rounds) != 2 || detail.Rounds[0].Head != "one" || detail.Rounds[0].Events[0].ReviewID != 4 ||
		!detail.Rounds[1].Current || detail.Developer.Route.SessionID == "" || detail.Task.Wake.Attempts != 2 ||
		detail.Task.Wake.Route.Target != "[redacted]" || detail.Task.HandoffState != "blocked" || !detail.Task.HasError {
		t.Fatal(out.Body)
	}
	var kinds []string
	for _, round := range detail.Rounds {
		if !sort.SliceIsSorted(round.Events, func(i, j int) bool { return round.Events[i].At.Before(round.Events[j].At) }) {
			t.Fatalf("unsorted timeline: %+v", round)
		}
		for _, event := range round.Events {
			kinds = append(kinds, event.Kind)
		}
	}
	wantKinds := []string{"review", "task", "attempt", "task", "wake", "handoff", "handoff", "alert", "review", "notification", "auto_merge", "post_approval"}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Fatalf("timeline: %v, want %v", kinds, wantKinds)
	}
	tag := out.Header().Get("ETag")
	head := request(t, s, "HEAD", path, "", 200)
	unchanged := request(t, s, "GET", path, `"other", W/`+tag, 304)
	if tag == "" || head.Header().Get("ETag") != tag || head.Body.Len() != 0 || unchanged.Body.Len() != 0 {
		t.Fatalf("invalid conditional response: %s %s %s", tag, head.Body, unchanged.Body)
	}
	request(t, s, "GET", "/api/v1/work/acme/project/404", "", 404)
	request(t, s, "GET", "/api/v1/work/acme/project/-1", "", 400)
	request(t, s, "GET", "/api/v1/pushes?repo=../../work", "", 400)
	for _, secretRoute := range []string{"/api/v1/tasks/secret/claim", "/api/v1/tasks/secret/retry",
		"/api/v1/notifications/ack", "/api/v1/work/acme/project/42/context", "/api/v1/config/export"} {
		request(t, s, "GET", secretRoute, "", 404)
		request(t, s, "POST", secretRoute, "", 405)
	}
	for _, method := range []string{"POST", "PATCH", "DELETE", "OPTIONS"} {
		request(t, s, method, "/api/v1/pushes", "", 405)
	}
	for _, path := range []string{"/api/v1/config?repo=acme/project&effective=true", "/api/v1/config", "/api/v1/repositories",
		"/api/v1/workspaces?repo=/PRIVATE_RAW", "/api/v1/pushes?repo=ACME/PROJECT", "/api/v1/runtime"} {
		request(t, s, "GET", path, "", 200)
	}
	config := responseData[configView](t, request(t, s, "GET", "/api/v1/config?repo=acme/project&effective=true", "", 200))
	if config.Sources["reviewer_login"] != "global" || config.Values["execution.result_seconds"] != float64(3) ||
		config.Values["task_blocked"] != nil || config.Values["reviewer_command"].(map[string]any)["configured"] != true {
		t.Fatal(config)
	}
	workspaces := responseData[workspaces[*route]](t, request(t, s, "GET", "/api/v1/workspaces", "", 200))
	pushes := responseData[[]push[*route]](t, request(t, s, "GET", "/api/v1/pushes?repo=acme/project", "", 200))
	if workspaces.FullSlots != 2 || workspaces.Allocations[0].TaskID != "review-2" ||
		pushes[0].Route.SessionID != detail.Developer.Route.SessionID {
		t.Fatal(workspaces, pushes)
	}
	if selfChecks.Load() != 0 {
		t.Fatal("dashboard polling triggered self-check")
	}
	request(t, s, "HEAD", "/api/v1/self-check", "", 200)
	crossSite := httptest.NewRequest("GET", "http://127.0.0.1/api/v1/self-check", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	rejected := httptest.NewRecorder()
	s.ServeHTTP(rejected, crossSite)
	if rejected.Code != 403 {
		t.Fatal(rejected.Code, rejected.Body)
	}
	request(t, s, "GET", "/api/v1/self-check", "", 200)
	request(t, s, "GET", "/api/v1/self-check", "", 502)
	if selfChecks.Load() != 2 {
		t.Fatal(selfChecks.Load())
	}
}

func TestDashboardAuth(t *testing.T) {
	if _, err := New(Options{Listen: "0.0.0.0:8790"}); err == nil {
		t.Fatal("non-loopback without token accepted")
	}
	if _, err := New(Options{Listen: "[::]:8790", Token: " "}); err == nil {
		t.Fatal("IPv6 wildcard without token accepted")
	}
	socket := mockSocket(t, fixtureHandler(t, new(atomic.Int32)))
	s := dashboard(t, Options{Listen: "0.0.0.0:8790", Socket: socket, Token: "access-key", SecureCookie: true})
	server := httptest.NewTLSServer(s)
	t.Cleanup(server.Close)
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	call := func(method, path, body, origin, csrf string, want int) (*http.Response, []byte) {
		t.Helper()
		r, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Origin", origin)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s %s returned %d, %s (%v)", method, path, res.StatusCode, data, err)
		}
		return res, data
	}
	const login = "/api/v1/auth/login"
	const logout = "/api/v1/auth/logout"
	_, raw := call("GET", "/api/v1/meta", "", "", "", 200)
	var m metaView
	if err := json.Unmarshal(raw, &m); err != nil || !m.AuthRequired || m.Authenticated || m.CSRF != "" {
		t.Fatal(string(raw))
	}
	call("GET", "/api/v1/overview", "", "", "", 401)
	call("GET", login, "", "", "", 405)
	call("POST", login, `{"token":"wrong"}`, "", "", 401)
	call("POST", login, `{"token":"access-key"}`, "https://foreign.example", "", 403)
	res, _ := call("POST", login, `{"token":"access-key"}`, server.URL, "", 204)
	cookie := res.Cookies()[0]
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Value == "access-key" {
		t.Fatal("incorrect session cookie")
	}
	call("GET", "/api/v1/overview", "", "", "", 200)
	_, raw = call("GET", "/api/v1/meta", "", "", "", 200)
	if err := json.Unmarshal(raw, &m); err != nil || !m.Authenticated || !m.DaemonReachable || m.CSRF == "" {
		t.Fatal(string(raw))
	}
	call("POST", logout, "", server.URL, "", 403)
	call("POST", logout, "", "https://foreign.example", m.CSRF, 403)
	res, _ = call("POST", logout, "", server.URL, m.CSRF, 204)
	if res.Cookies()[0].MaxAge != -1 {
		t.Fatal("session cookie was not removed")
	}
	replay := httptest.NewRequest("GET", server.URL+"/api/v1/overview", nil)
	replay.AddCookie(cookie)
	out := httptest.NewRecorder()
	s.ServeHTTP(out, replay)
	if out.Code != 401 {
		t.Fatal("logged-out session was still usable")
	}
	local := dashboard(t, Options{Socket: socket, TrustedHost: "dashboard.example"})
	for host, want := range map[string]int{"evil.example": 403, "dashboard.example": 200, "[::1]:8790": 200, "localhost:8790": 200} {
		r := httptest.NewRequest("GET", "http://"+host+"/api/v1/meta", nil)
		out := httptest.NewRecorder()
		local.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("%s: %d, want %d", host, out.Code, want)
		}
	}
}

func TestDashboardCacheAndOffline(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	socket := mockSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/runtime" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		n := hits.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		fmt.Fprintf(w, `{"poll_seconds":%d,"providers":[]}`, n)
	}))
	s := dashboard(t, Options{Socket: socket})
	const path = "/api/v1/runtime"
	first, cancel := context.WithCancel(context.Background())
	canceled := make(chan struct{})
	go func() {
		defer close(canceled)
		r := httptest.NewRequest("GET", "http://127.0.0.1"+path, nil).WithContext(first)
		s.ServeHTTP(httptest.NewRecorder(), r)
	}()
	<-started
	cancel()
	<-canceled
	results := make(chan *httptest.ResponseRecorder, 16)
	var group sync.WaitGroup
	for i := 0; i < cap(results); i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			r := httptest.NewRequest("GET", "http://127.0.0.1"+path, nil)
			out := httptest.NewRecorder()
			s.ServeHTTP(out, r)
			results <- out
		}()
	}
	close(release)
	group.Wait()
	close(results)
	for out := range results {
		if out.Code != 200 || !strings.Contains(out.Body.String(), `"poll_seconds":1`) {
			t.Fatal(out.Code, out.Body)
		}
	}
	if hits.Load() != 1 {
		t.Fatal("concurrent requests were not coalesced", hits.Load())
	}
	s.cache.Invalidate()
	second := request(t, s, "GET", path, "", 200)
	if !strings.Contains(second.Body.String(), `"poll_seconds":2`) {
		t.Fatal(second.Body)
	}
	time.Sleep(snapshotTTL + 10*time.Millisecond)
	third := request(t, s, "GET", path, second.Header().Get("ETag"), 200)
	if !strings.Contains(third.Body.String(), `"poll_seconds":3`) {
		t.Fatal(third.Body)
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	s.client.CloseIdleConnections()
	s.cache.Invalidate()
	for _, path := range []string{path, "/api/v1/overview"} {
		offline := request(t, s, "GET", path, "", 503)
		if !strings.Contains(offline.Body.String(), `"daemon_reachable":false`) ||
			strings.Contains(offline.Body.String(), socket) || !strings.Contains(offline.Body.String(), "daemon is unavailable") {
			t.Fatal(offline.Body)
		}
	}
	meta := request(t, s, "GET", "/api/v1/meta", "", 200)
	if !strings.Contains(meta.Body.String(), `"daemon_reachable":false`) {
		t.Fatal(meta.Body)
	}
}

func TestWritableGateDefaultsClosed(t *testing.T) {
	s := dashboard(t, Options{})
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("mutation passed the v1 gate") })
	request(t, s.requireWritable(next), "POST", "/future-write", "", 405)
}
