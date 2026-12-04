// Package adaptertest supplies integration fixtures for Ink's adapter boundary.
package adaptertest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution/httpagent"
)

// New exercises the production HTTP client and server with test-controlled responses.
func New(t testing.TB, handle httpagent.HandlerFunc, requireACK bool, capabilities ...string) *httpagent.Executor {
	t.Helper()
	const token = "fixture-token"
	mux := http.NewServeMux()
	mux.Handle("/v1/execute", httpagent.Handler(token, handle))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	executor, err := httpagent.New(server.Client(), server.URL+"/v1/execute", token, capabilities, false, requireACK)
	if err != nil {
		t.Fatal(err)
	}
	return executor
}
