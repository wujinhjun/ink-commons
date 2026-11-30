//go:build linux || darwin

package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	snapshotTTL     = 2500 * time.Millisecond
	readTimeout     = 3 * time.Second
	workReadTimeout = 10 * time.Second
	maxResponse     = 32 << 20
	maxWorkRecord   = 4 << 20
	maxWorkRecords  = 10_000
)

type daemonError struct{ status int }

func (e daemonError) Error() string { return http.StatusText(e.status) }

func (s *Server) get(ctx context.Context, path string, dst any) error {
	return s.readDaemon(ctx, path, func(src io.Reader) error {
		body, err := io.ReadAll(io.LimitReader(src, maxResponse+1))
		if err != nil {
			return daemonError{0}
		}
		if len(body) > maxResponse || json.Unmarshal(body, dst) != nil {
			return daemonError{502}
		}
		return nil
	})
}

func (s *Server) readDaemon(ctx context.Context, path string, read func(io.Reader) error) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://ink"+path, nil)
	if err != nil {
		return err
	}
	res, err := s.client.Do(request)
	if err != nil {
		return daemonError{0}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return daemonError{res.StatusCode}
	}
	return read(res.Body)
}

func decodeWorkOverview(ctx context.Context, src io.Reader, dst *[]workSummary) error {
	// Bound reads before Decode buffers a value. Refill only the bytes the
	// decoder consumed so bytes it read ahead still count toward the budget.
	const framingAllowance = 64 << 10
	limited := &io.LimitedReader{R: src, N: maxWorkRecord + framingAllowance}
	decoder := json.NewDecoder(limited)
	var offset int64
	refill := func() {
		next := decoder.InputOffset()
		limited.N += next - offset
		offset = next
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return daemonError{502}
	}
	refill()
	var work []workSummary
	for decoder.More() {
		if ctx.Err() != nil {
			return daemonError{0}
		}
		if len(work) == maxWorkRecords {
			return daemonError{502}
		}
		start := decoder.InputOffset()
		var item overviewInput
		if err := decoder.Decode(&item); err != nil {
			return daemonError{502}
		}
		next := decoder.InputOffset()
		limit := int64(maxWorkRecord)
		if len(work) > 0 {
			// Compact JSON arrays include a leading comma before subsequent elements.
			limit++
		}
		if next-start > limit {
			return daemonError{502}
		}
		summary, err := item.project()
		if err != nil {
			return daemonError{502}
		}
		work = append(work, summary)
		limited.N += next - offset
		offset = next
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
		return daemonError{502}
	}
	refill()
	if _, err := decoder.Token(); err != io.EOF || limited.N == 0 {
		return daemonError{502}
	}
	if ctx.Err() != nil {
		return daemonError{0}
	}
	*dst = work
	return nil
}

type response struct {
	DaemonReachable bool   `json:"daemon_reachable"`
	Error           string `json:"error,omitempty"`
	Data            any    `json:"data,omitempty"`
}

func makeSnapshot(status int, data any, daemonReachable bool, message string) snapshot {
	return encodeSnapshot(status, response{daemonReachable, message, data})
}

func encodeSnapshot(status int, data any) snapshot {
	body, err := json.Marshal(data)
	if err != nil {
		body = []byte(`{"daemon_reachable":true,"error":"Could not encode dashboard data"}`)
		status = 500
	}
	return snapshot{status, body, fmt.Sprintf(`"%x"`, sha256.Sum256(body))}
}

func result(data any, err error) snapshot {
	var upstream daemonError
	switch {
	case err == nil:
		return makeSnapshot(200, data, true, "")
	case !errors.As(err, &upstream):
		return makeSnapshot(500, nil, true, "Could not load data")
	case upstream.status == 0:
		return makeSnapshot(503, nil, false, "Ink daemon is unavailable or timed out")
	case upstream.status == 404:
		return makeSnapshot(404, nil, true, "Requested daemon resource was not found")
	case upstream.status == 400:
		return makeSnapshot(400, nil, true, "Daemon rejected the query")
	default:
		return makeSnapshot(502, nil, true, "Ink daemon could not return this data")
	}
}

func writeSnapshot(w http.ResponseWriter, r *http.Request, value snapshot) {
	w.Header().Set("Content-Type", "application/json")
	if value.status == 200 {
		w.Header().Set("ETag", value.etag)
		for _, candidate := range strings.Split(strings.Join(r.Header.Values("If-None-Match"), ","), ",") {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" || strings.TrimPrefix(candidate, "W/") == value.etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(value.body)))
	w.WriteHeader(value.status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(value.body)
	}
}

func (s *Server) query(w http.ResponseWriter, r *http.Request, key string, ttl, timeout time.Duration, load func(context.Context) snapshot) {
	value, ok := s.cache.read(r.Context(), key, ttl, func(ctx context.Context) snapshot {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return load(ctx)
	})
	if ok {
		writeSnapshot(w, r, value)
	}
}

type metaView struct {
	Writable        bool   `json:"writable"`
	AuthRequired    bool   `json:"auth_required"`
	Authenticated   bool   `json:"authenticated"`
	DaemonReachable bool   `json:"daemon_reachable"`
	Version         string `json:"web_version"`
	Revision        string `json:"web_revision"`
	CSRF            string `json:"csrf_token,omitempty"`
}

func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	active, authenticated := s.auth.session(r)
	view := metaView{Writable: s.writable, AuthRequired: s.auth.required, Authenticated: authenticated,
		Version: s.version, Revision: s.revision, CSRF: active.csrf}
	if authenticated {
		value, ok := s.cache.read(r.Context(), "/healthz", snapshotTTL, func(ctx context.Context) snapshot {
			ctx, cancel := context.WithTimeout(ctx, readTimeout)
			defer cancel()
			var daemon health
			return result(nil, s.get(ctx, "/healthz", &daemon))
		})
		if !ok {
			return
		}
		view.DaemonReachable = value.status == http.StatusOK
	}
	w.Header().Set("Vary", "Cookie")
	writeSnapshot(w, r, encodeSnapshot(200, view))
}

type overviewView struct {
	Health       *health        `json:"health"`
	Runtime      *runtimeInfo   `json:"runtime"`
	Work         []workSummary  `json:"work"`
	Counts       map[string]int `json:"counts"`
	Repositories []repository   `json:"repositories"`
	Unavailable  []string       `json:"unavailable,omitempty"`
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	s.query(w, r, "/overview", snapshotTTL, workReadTimeout, func(ctx context.Context) snapshot {
		view := overviewView{Work: []workSummary{}, Repositories: []repository{}, Counts: map[string]int{
			"attention": 0, "review": 0, "dev": 0, "merge": 0, "inactive": 0,
		}}
		var daemon health
		var work []workSummary
		var runtime runtimeInfo
		var repos []repository
		getResource := func(path string, dest any) func() error {
			return func() error {
				ctx, cancel := context.WithTimeout(ctx, readTimeout)
				defer cancel()
				return s.get(ctx, path, dest)
			}
		}
		requests := []struct {
			name string
			load func() error
		}{
			{"health", getResource("/healthz", &daemon)},
			{"runtime", getResource("/v1/runtime", &runtime)},
			{"work", func() error {
				return s.readDaemon(ctx, "/v1/work?view=summary", func(src io.Reader) error {
					return decodeWorkOverview(ctx, src, &work)
				})
			}},
			{"repositories", getResource("/v1/repositories", &repos)},
		}
		failures := make([]error, len(requests))
		var group sync.WaitGroup
		for i, req := range requests {
			group.Add(1)
			go func() {
				defer group.Done()
				failures[i] = req.load()
			}()
		}
		group.Wait()
		if failures[0] != nil {
			return result(nil, failures[0])
		}
		view.Health = &daemon
		for i, failure := range failures {
			if failure != nil {
				view.Unavailable = append(view.Unavailable, requests[i].name)
			}
		}
		if failures[1] == nil {
			view.Runtime = &runtime
		}
		if failures[2] == nil {
			for _, summary := range work {
				view.Counts[summary.Bucket]++
			}
			if work != nil {
				view.Work = work
			}
			slices.SortFunc(view.Work, compareSummary)
		}
		if failures[3] == nil && repos != nil {
			view.Repositories = repos
		}
		return result(view, nil)
	})
}

var repositoryName = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+$`)

func validRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return repositoryName.MatchString(repo) && owner != "." && owner != ".." && name != "." && name != ".."
}

func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	repo := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("repo"))
	number, err := strconv.Atoi(r.PathValue("number"))
	if !validRepo(repo) || err != nil || number <= 0 {
		apiError(w, 400, "Expected owner/repo and a positive pull request number")
		return
	}
	path := fmt.Sprintf("/v1/work/%s/%d", repo, number)
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		var work workInput
		if err := s.get(ctx, path, &work); err != nil {
			return result(nil, err)
		}
		return result(s.detail(work), nil)
	})
}

func (s *Server) repositories(w http.ResponseWriter, r *http.Request) {
	const path = "/v1/repositories"
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		repos := []repository{}
		err := s.get(ctx, path, &repos)
		return result(repos, err)
	})
}

func repoQuery(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo := strings.ToLower(r.URL.Query().Get("repo"))
	if repo != "" && !validRepo(repo) {
		apiError(w, 400, "Expected owner/repo")
		return "", false
	}
	return repo, true
}

func (s *Server) configuration(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoQuery(w, r)
	if !ok {
		return
	}
	effective := r.URL.Query().Get("effective") == "true"
	params := url.Values{"repo": {repo}, "effective": {strconv.FormatBool(effective)}}
	path := "/v1/config?" + params.Encode()
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		var input configInput
		if err := s.get(ctx, path, &input); err != nil {
			return result(nil, err)
		}
		return result(s.config(input, repo, effective), nil)
	})
}

func (s *Server) workspaces(w http.ResponseWriter, r *http.Request) {
	const path = "/v1/workspaces"
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		var input workspaces
		if err := s.get(ctx, path, &input); err != nil {
			return result(nil, err)
		}
		for i := range input.Allocations {
			input.Allocations[i].Provider = providerLabel(input.Allocations[i].Provider)
		}
		return result(input, nil)
	})
}

func (s *Server) pushes(w http.ResponseWriter, r *http.Request) {
	repo, ok := repoQuery(w, r)
	if !ok {
		return
	}
	path := "/v1/pushes?" + url.Values{"repo": {repo}}.Encode()
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		var input []push
		if err := s.get(ctx, path, &input); err != nil {
			return result(nil, err)
		}
		for i := range input {
			input[i].Provider = providerLabel(input[i].Provider)
		}
		return result(input, nil)
	})
}

func providerLabel(name string) string {
	if name != "" && !routeLabel.MatchString(name) {
		return "[redacted]"
	}
	return name
}

func (s *Server) runtime(w http.ResponseWriter, r *http.Request) {
	const path = "/v1/runtime"
	s.query(w, r, path, snapshotTTL, readTimeout, func(ctx context.Context) snapshot {
		var view runtimeInfo
		err := s.get(ctx, path, &view)
		return result(view, err)
	})
}

func (s *Server) selfCheck(w http.ResponseWriter, r *http.Request) {
	const path = "/v1/self-check"
	if r.Method == http.MethodHead {
		// HEAD can probe this route without asking the daemon to contact GitHub.
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Header.Get("X-Ink-Self-Check") != "1" || !s.strictOrigin(r) {
		apiError(w, 403, "A same-origin self-check request is required")
		return
	}
	if retry := s.cache.beginSelfCheck(time.Now()); retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int((retry+time.Second-1)/time.Second)))
		apiError(w, 429, "Self-check is cooling down or still running")
		return
	}
	defer s.cache.finishSelfCheck()
	ctx, cancel := context.WithTimeout(r.Context(), 22*time.Second)
	defer cancel()
	var view struct {
		Status string `json:"status"`
	}
	err := s.get(ctx, path, &view)
	var upstream daemonError
	if errors.As(err, &upstream) && upstream.status == http.StatusServiceUnavailable {
		writeSnapshot(w, r, makeSnapshot(502, nil, true, "Daemon self-check could not verify GitHub access"))
		return
	}
	writeSnapshot(w, r, result(view, err))
}
