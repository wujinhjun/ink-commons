//go:build linux || darwin

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigure(t *testing.T) {
	invalidTemplate := filepath.Join(t.TempDir(), "invalid.tmpl")
	if err := os.WriteFile(invalidTemplate, []byte("{{ if }}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		args      []string
		unset     string
		wantError string
	}{
		{name: "missing provider", wantError: "--provider"},
		{name: "missing token", args: []string{"--provider", "webhook"}, unset: "INK_ADAPTER_TOKEN", wantError: "INK_ADAPTER_TOKEN"},
		{name: "missing URL", args: []string{"--provider", "webhook"}, unset: "INK_WEBHOOK_URL", wantError: "INK_WEBHOOK_URL"},
		{name: "non-loopback", args: []string{"--provider", "webhook", "--listen", "0.0.0.0:8788"}, wantError: "loopback"},
		{name: "invalid template flag", args: []string{"--provider", "webhook", "--prompt-template", invalidTemplate}, wantError: "parse prompt template"},
		{name: "invalid template env", args: []string{"--provider", "webhook"}, wantError: "parse prompt template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"INK_ADAPTER_TOKEN": "token", "INK_WEBHOOK_URL": "http://127.0.0.1:9900"}
			if tc.name == "invalid template env" {
				env["INK_WEBHOOK_PROMPT_TEMPLATE"] = invalidTemplate
			}
			delete(env, tc.unset)
			server, err := configure(tc.args, func(key string) string { return env[key] }, &bytes.Buffer{})
			if err == nil || server != nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("configure returned server %v and error %v, want %s", server, err, tc.wantError)
			}
		})
	}
}

func TestVersionAndHandler(t *testing.T) {
	var out bytes.Buffer
	if server, err := configure([]string{"--version"}, func(string) string { return "" }, &out); err != nil ||
		server != nil || out.String() != buildVersion+" "+buildRevision+"\n" {
		t.Fatalf("version output %q, error %v", out.String(), err)
	}
	env := map[string]string{"INK_ADAPTER_TOKEN": "token", "INK_WEBHOOK_URL": "http://127.0.0.1:9900"}
	server, err := configure([]string{"--provider", "webhook"}, func(key string) string { return env[key] }, &out)
	if err != nil || server.Addr != "127.0.0.1:8788" {
		t.Fatalf("default listener: %v, %v", server, err)
	}
	for _, tc := range []struct {
		path, auth string
		status     int
	}{
		{"/", "", 404},
		{"/v1/execute", "", 401},
		{"/v1/execute", "Bearer wrong", 401},
		{"/v1/execute", "Bearer token", 405},
	} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		server.Handler.ServeHTTP(w, request)
		if w.Code != tc.status {
			t.Errorf("%s: status %d, want %d", tc.path, w.Code, tc.status)
		}
	}
}

func TestHTTPSAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name, token, secret string
	}{
		{name: "no credentials"},
		{name: "bearer only", token: "token"},
		{name: "HMAC only", secret: "secret"},
		{name: "both", token: "token", secret: "secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"INK_ADAPTER_TOKEN":  "inbound",
				"INK_WEBHOOK_URL":    "https://example.com/hook",
				"INK_WEBHOOK_TOKEN":  tc.token,
				"INK_WEBHOOK_SECRET": tc.secret,
			}
			server, err := configure([]string{"--provider", "webhook"}, func(key string) string { return env[key] }, &bytes.Buffer{})
			if wantServer := tc.token != "" || tc.secret != ""; (server != nil) != wantServer || (err == nil) != wantServer {
				t.Fatalf("configure returned server %v and error %v, want server=%v", server, err, wantServer)
			}
		})
	}
}
