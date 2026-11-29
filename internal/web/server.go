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
	TLSCert      string
	TLSKey       string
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
	external     bool
}

func New(options Options) (*Server, error) {
	if options.Listen == "" {
		options.Listen = DefaultListen
	}
	host, _, err := net.SplitHostPort(options.Listen)
	if err != nil {
		return nil, errors.New("listen address must be host:port")
	}
	external := !loopback(host)
	tls := options.TLSCert != "" && options.TLSKey != ""
	if (external || options.TLSCert != "" || options.TLSKey != "") && !tls {
		return nil, errors.New("TLS requires both --tls-cert and --tls-key (mandatory on non-loopback listeners)")
	}
	if external && strings.TrimSpace(options.Token) == "" {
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
			required: strings.TrimSpace(options.Token) != "", secure: options.SecureCookie || tls,
			token: sha256.Sum256([]byte(options.Token)), sessions: make(map[string]session),
		},
		external: external, trustedHost: options.TrustedHost, version: options.Version, revision: options.Revision,
	}
	if _, err := rand.Read(s.redactionKey[:]); err != nil {
		return nil, fmt.Errorf("initialize dashboard: %w", err)
	}
	s.mux.Handle("/api/v1/auth/login", methods("POST", http.HandlerFunc(s.auth.login)))
	s.mux.Handle("/api/v1/auth/logout", methods("POST", http.HandlerFunc(s.auth.logout)))
	s.mux.Handle("/api/v1/meta", methods("GET, HEAD", http.HandlerFunc(s.meta)))
	for path, handler := range map[string]http.HandlerFunc{
		"/api/v1/overview":                     s.overview,
		"/api/v1/work/{owner}/{repo}/{number}": s.work,
		"/api/v1/repositories":                 s.repositories,
		"/api/v1/config":                       s.configuration,
		"/api/v1/workspaces":                   s.workspaces,
		"/api/v1/pushes":                       s.pushes,
		"/api/v1/runtime":                      s.runtime,
		"/api":                                 unknownEndpoint,
		"/api/":                                unknownEndpoint,
	} {
		s.mux.Handle(path, methods("GET, HEAD", s.requireSession(handler)))
	}
	s.mux.Handle("/api/v1/self-check", methods("GET, HEAD, POST", s.requireSession(http.HandlerFunc(s.selfCheck))))
	s.mux.Handle("/", methods("GET, HEAD", staticFiles(options.Assets)))
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.external && r.TLS == nil {
		apiError(w, 403, "HTTPS is required")
		return
	}
	// A configured proxy Host also restricts authenticated listeners.
	if (!s.auth.required || s.trustedHost != "") && !loopback(hostName(r.Host)) &&
		(s.trustedHost == "" || !strings.EqualFold(s.trustedHost, r.Host)) {
		apiError(w, 403, "Host is not allowed")
		return
	}
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	s.mux.ServeHTTP(w, r)
}

func methods(allow string, next http.Handler) http.Handler {
	allowed := strings.Split(allow, ", ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, method := range allowed {
			if r.Method == method {
				next.ServeHTTP(w, r)
				return
			}
		}
		rejectMethod(w, allow)
	})
}

func unknownEndpoint(w http.ResponseWriter, _ *http.Request) {
	apiError(w, 404, "Unknown dashboard endpoint")
}

func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.session(r); !ok {
			apiError(w, 401, "Login required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireWritable is the gate for future mutation handlers. V1 registers
// no business mutations and never sets writable.
func (s *Server) requireWritable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active, ok := s.auth.session(r)
		if !ok {
			apiError(w, 401, "Login required")
			return
		}
		if !validCSRF(r, active) || !s.strictOrigin(r) {
			apiError(w, 403, "CSRF validation failed")
			return
		}
		if !s.writable {
			rejectMethod(w, "GET, HEAD")
			return
		}
		out := &writeResponse{ResponseWriter: w, invalidate: s.cache.Invalidate}
		next.ServeHTTP(out, r)
		if !out.started {
			s.cache.Invalidate()
		}
	})
}

// Invalidate after the handler has committed the write and before responding.
type writeResponse struct {
	http.ResponseWriter
	invalidate func()
	started    bool
}

func (w *writeResponse) WriteHeader(status int) {
	if !w.started && status >= 200 {
		w.started = true
		if status < 300 {
			w.invalidate()
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *writeResponse) Write(data []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *writeResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
