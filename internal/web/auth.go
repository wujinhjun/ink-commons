//go:build linux || darwin

package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie  = "ink_web_session"
	sessionTTL     = 12 * time.Hour
	maxWebSessions = 256
)

type session struct {
	csrf    string
	expires time.Time
}

type auth struct {
	required bool
	secure   bool
	token    [32]byte

	mu       sync.Mutex
	sessions map[string]session
}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func hostName(authority string) string {
	if host, _, err := net.SplitHostPort(authority); err == nil {
		return host
	}
	fixed, found := strings.CutPrefix(authority, "[")
	if found {
		return strings.TrimSuffix(fixed, "]")
	}
	return authority
}

func (a *auth) session(r *http.Request) (session, bool) {
	if !a.required {
		return session{}, true
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(cookie.Value) != 64 {
		return session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	active, ok := a.sessions[cookie.Value]
	if ok && !time.Now().Before(active.expires) {
		delete(a.sessions, cookie.Value)
		return session{}, false
	}
	return active, ok
}

func sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && strings.EqualFold(u.Host, r.Host)
}

// Origin is required for browser actions that trigger external work.
func (s *Server) strictOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	u, err := url.Parse(origins[0])
	scheme := "http"
	if r.TLS != nil || (!s.external && s.auth.secure) {
		scheme = "https"
	}
	return err == nil && u.Scheme == scheme && strings.EqualFold(u.Host, r.Host) &&
		u.User == nil && u.Path == "" && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" &&
		!strings.Contains(origins[0], "#")
}

func validCSRF(r *http.Request, active session) bool {
	return active.csrf != "" && sameOrigin(r) &&
		subtle.ConstantTimeCompare([]byte(active.csrf), []byte(r.Header.Get("X-CSRF-Token"))) == 1
}

func (a *auth) writeCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", HttpOnly: true,
		Secure: a.secure, SameSite: http.SameSiteLaxMode, MaxAge: maxAge})
}

func (a *auth) login(w http.ResponseWriter, r *http.Request) {
	if !a.required {
		apiError(w, 404, "Login is disabled")
		return
	}
	if !sameOrigin(r) {
		apiError(w, 403, "Origin is not allowed")
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		apiError(w, 415, "Expected application/json")
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	body := http.MaxBytesReader(w, r.Body, 8192)
	defer body.Close()
	d := json.NewDecoder(body)
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		apiError(w, 400, "Invalid login request")
		return
	}
	token := sha256.Sum256([]byte(input.Token))
	if subtle.ConstantTimeCompare(token[:], a.token[:]) != 1 {
		apiError(w, 401, "Invalid access token")
		return
	}

	var random [64]byte
	if _, err := rand.Read(random[:]); err != nil {
		apiError(w, 500, "Could not create a session")
		return
	}
	id := hex.EncodeToString(random[:32])
	active := session{csrf: hex.EncodeToString(random[32:]), expires: time.Now().Add(sessionTTL)}
	a.mu.Lock()
	for key, existing := range a.sessions {
		if !time.Now().Before(existing.expires) {
			delete(a.sessions, key)
		}
	}
	if previous, err := r.Cookie(sessionCookie); err == nil {
		delete(a.sessions, previous.Value)
	}
	if len(a.sessions) >= maxWebSessions {
		a.mu.Unlock()
		apiError(w, 429, "Session capacity reached")
		return
	}
	a.sessions[id] = active
	a.mu.Unlock()

	a.writeCookie(w, id, int(sessionTTL.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if !a.required {
		apiError(w, 404, "Login is disabled")
		return
	}
	active, ok := a.session(r)
	if !ok {
		apiError(w, 401, "Login required")
		return
	}
	if !validCSRF(r, active) {
		apiError(w, 403, "CSRF validation failed")
		return
	}
	cookie, _ := r.Cookie(sessionCookie)
	a.mu.Lock()
	delete(a.sessions, cookie.Value)
	a.mu.Unlock()
	a.writeCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
