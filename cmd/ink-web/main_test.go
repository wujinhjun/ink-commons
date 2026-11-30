//go:build linux || darwin

package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestListenValidation(t *testing.T) {
	for _, tc := range []struct {
		name, listen, token, want string
		flags                     []string
	}{
		{name: "wildcard", listen: "0.0.0.0:0", token: "token", want: "requires both --tls-cert and --tls-key"},
		{name: "IPv6 wildcard", listen: "[::]:0", token: "token", want: "requires both --tls-cert and --tls-key"},
		{name: "only certificate", listen: "0.0.0.0:0", token: "token", flags: []string{"--tls-cert=cert.pem"}, want: "requires both --tls-cert and --tls-key"},
		{name: "only key on loopback", listen: "127.0.0.1:0", flags: []string{"--tls-key=key.pem"}, want: "requires both --tls-cert and --tls-key"},
		{name: "no token", listen: "0.0.0.0:0", flags: []string{"--tls-cert=cert.pem", "--tls-key=key.pem"}, want: "requires an access token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_DASHBOARD_TOKEN", tc.token)
			args := []string{"--listen=" + tc.listen, "--data=" + t.TempDir(), "--auth-token-env=TEST_DASHBOARD_TOKEN"}
			if err := run(append(args, tc.flags...)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCLIHelper(t *testing.T) {
	if i := slices.Index(os.Args, "--"); i >= 0 {
		if err := run(os.Args[i+1:]); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCLIStartsWithTLSOrLoopbackHTTP(t *testing.T) {
	certSource := httptest.NewTLSServer(http.NotFoundHandler())
	pair := certSource.TLS.Certificates[0]
	certSource.Close()
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for _, file := range []struct {
		path, kind string
		data       []byte
	}{
		{certFile, "CERTIFICATE", pair.Certificate[0]}, {keyFile, "PRIVATE KEY", key},
	} {
		if err := os.WriteFile(file.path, pem.EncodeToMemory(&pem.Block{Type: file.kind, Bytes: file.data}), 0600); err != nil {
			t.Fatal(err)
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(certSource.Certificate())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	for _, tc := range []struct {
		name, listen, scheme string
		flags                []string
		secure               bool
	}{
		{"external TLS", "0.0.0.0:0", "https", []string{"--tls-cert=" + certFile, "--tls-key=" + keyFile}, true},
		{"local HTTP", "localhost:0", "http", nil, false},
		{"local reverse proxy", "127.0.0.1:0", "http", []string{"--secure-cookie", "--trusted-host=dashboard.example"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			args := []string{"-test.run=^TestCLIHelper$", "--", "--data=" + dir, "--listen=" + tc.listen, "--auth-token-env=TEST_DASHBOARD_TOKEN"}
			cmd := exec.CommandContext(ctx, os.Args[0], append(args, tc.flags...)...)
			cmd.Env = append(os.Environ(), "TEST_DASHBOARD_TOKEN=cli-token")
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = cmd.Process.Signal(os.Interrupt)
				if err := cmd.Wait(); err != nil {
					t.Errorf("exit ink-web: %v", err)
				}
			}()
			scanner := bufio.NewScanner(stderr)
			const marker = "listening on "
			line := ""
			for scanner.Scan() {
				line = scanner.Text()
				_, address, ok := strings.Cut(line, marker)
				if !ok {
					continue
				}
				_, port, err := net.SplitHostPort(address)
				if err != nil {
					t.Fatal(err)
				}
				endpoint := "://127.0.0.1:" + port + "/api/v1/auth/login"
				res, err := client.Post(tc.scheme+endpoint, "application/json", strings.NewReader(`{"token":"cli-token"}`))
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				cookies := res.Cookies()
				if res.StatusCode != 204 || len(cookies) != 1 || cookies[0].Secure != tc.secure {
					t.Fatalf("login: status=%d cookies=%v", res.StatusCode, cookies)
				}
				if tc.scheme == "https" {
					plain, err := client.Post("http"+endpoint, "application/json", strings.NewReader(`{"token":"cli-token"}`))
					if err == nil {
						plain.Body.Close()
						if plain.StatusCode != http.StatusBadRequest || len(plain.Cookies()) != 0 {
							t.Fatalf("plain HTTP reached HTTPS login: %d", plain.StatusCode)
						}
					}
				}
				return
			}
			t.Fatalf("listener did not start: %q (%v)", line, scanner.Err())
		})
	}
}
