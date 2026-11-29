//go:build linux || darwin

package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"
)

const DefaultListen = "127.0.0.1:8790"

type Options struct {
	Listen       string
	Socket       string
	Token        string
	SecureCookie bool
	TrustedHost  string
	Version      string
	Revision     string
	Assets       fs.FS
}

type Server struct {
	mux          *http.ServeMux
	cache        snapshotCache
	client       *http.Client
	auth         auth
	trustedHost  string
	version      string
	revision     string
	redactionKey [32]byte
	writable     bool
}

func New(options Options) (*Server, error) {
	if options.Listen == "" {
		options.Listen = DefaultListen
	}
	host, _, err := net.SplitHostPort(options.Listen)
	if err != nil {
		return nil, errors.New("listen address must be host:port")
	}
	if !loopback(host) && strings.TrimSpace(options.Token) == "" {
		return nil, errors.New("a non-loopback listen address requires an access token")
	}

	s := &Server{
		mux: http.NewServeMux(),
		client: &http.Client{
			Timeout:       23 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", options.Socket)
				},
				MaxIdleConns: 8, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 16,
				IdleConnTimeout: 30 * time.Second,
			},
		},
		auth: auth{
			required: strings.TrimSpace(options.Token) != "", secure: options.SecureCookie,
			token: sha256.Sum256([]byte(options.Token)), sessions: make(map[string]session),
		},
		trustedHost: options.TrustedHost, version: options.Version, revision: options.Revision,
	}
	if _, err := rand.Read(s.redactionKey[:]); err != nil {
		return nil, fmt.Errorf("initialize dashboard: %w", err)
	}
	s.mux.HandleFunc("POST /api/v1/auth/login", s.auth.login)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.auth.logout)
	s.mux.HandleFunc("/api/v1/meta", s.meta)
	s.mux.HandleFunc("/api/v1/overview", s.overview)
	s.mux.HandleFunc("/api/v1/work/{owner}/{repo}/{number}", s.work)
	s.mux.HandleFunc("/api/v1/repositories", s.repositories)
	s.mux.HandleFunc("/api/v1/config", s.configuration)
	s.mux.HandleFunc("/api/v1/workspaces", s.workspaces)
	s.mux.HandleFunc("/api/v1/pushes", s.pushes)
	s.mux.HandleFunc("/api/v1/runtime", s.runtime)
	s.mux.HandleFunc("/api/v1/self-check", s.selfCheck)
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) { apiError(w, 404, "Unknown dashboard endpoint") })
	s.mux.Handle("/", staticFiles(options.Assets))
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// Protect local, unauthenticated browsers against DNS rebinding. An
	// explicitly trusted reverse proxy may supply its public Host.
	if !s.auth.required && !loopback(hostName(r.Host)) &&
		(s.trustedHost == "" || !strings.EqualFold(s.trustedHost, r.Host)) {
		apiError(w, 403, "Host is not allowed")
		return
	}

	isAPI := r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/")
	if isAPI {
		w.Header().Set("Cache-Control", "no-store")
	}
	switch r.URL.Path {
	case "/api/v1/auth/login", "/api/v1/auth/logout":
		if r.Method != http.MethodPost {
			rejectMethod(w, "POST")
			return
		}
	default:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			rejectMethod(w, "GET, HEAD")
			return
		}
		if isAPI && r.URL.Path != "/api/v1/meta" {
			if _, ok := s.auth.session(r); !ok {
				apiError(w, 401, "Login required")
				return
			}
		}
	}
	s.mux.ServeHTTP(w, r)
}

// requireWritable is the gate for future mutation handlers. V1 registers
// no business mutations and never sets writable.
func (s *Server) requireWritable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.writable {
			rejectMethod(w, "GET, HEAD")
			return
		}
		active, ok := s.auth.session(r)
		if !ok {
			apiError(w, 401, "Login required")
			return
		}
		if !validCSRF(r, active) {
			apiError(w, 403, "CSRF validation failed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func rejectMethod(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	apiError(w, 405, "Method not allowed")
}

func apiError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

func staticFiles(assets fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if assets != nil && fs.ValidPath(path) {
			if info, err := fs.Stat(assets, path); err == nil && info.Mode().IsRegular() {
				http.FileServerFS(assets).ServeHTTP(w, r)
				return
			}
		}
		if assets == nil && r.URL.Path == "/" {
			http.Error(w, "Dashboard assets are unavailable. Build ink-web with make build-web.", http.StatusServiceUnavailable)
			return
		}
		http.NotFound(w, r)
	})
}
