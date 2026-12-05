//go:build linux || darwin

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wujinhjun/ink-commons/internal/execution/webhook"
)

var (
	buildVersion  = "development"
	buildRevision = "development"
)

func configure(args []string, getenv func(string) string, output io.Writer) (*http.Server, error) {
	flags := flag.NewFlagSet("ink-adapter-webhook", flag.ContinueOnError)
	flags.SetOutput(output)
	version := flags.Bool("version", false, "print the build version and revision")
	addr := flags.String("listen", "127.0.0.1:8788", "loopback listen address")
	provider := flags.String("provider", "", "persistent Ink provider name")
	templatePath := flags.String("prompt-template", getenv("INK_WEBHOOK_PROMPT_TEMPLATE"), "path to a Go text/template file")
	appendPrompt := flags.String("prompt-append", getenv("INK_WEBHOOK_PROMPT_APPEND"), "text appended to the default prompt")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil
		}
		return nil, err
	}
	if flags.NArg() != 0 {
		return nil, fmt.Errorf("unexpected positional arguments")
	}
	if *version {
		_, err := fmt.Fprintln(output, buildVersion, buildRevision)
		return nil, err
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil || port == "" || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("listen address must be a loopback IP and port")
	}
	token := getenv("INK_ADAPTER_TOKEN")
	if strings.TrimSpace(*provider) == "" || strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("configure --provider and INK_ADAPTER_TOKEN")
	}
	adapter, err := webhook.New(getenv("INK_WEBHOOK_URL"), getenv("INK_WEBHOOK_TOKEN"), getenv("INK_WEBHOOK_SECRET"), *templatePath, *appendPrompt)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/execute", adapter.Handler(*provider, token))
	return &http.Server{
		Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second,
	}, nil
}

func main() {
	server, err := configure(os.Args[1:], os.Getenv, os.Stdout)
	if err == nil && server != nil {
		slog.Info("webhook adapter listening", "address", server.Addr)
		err = server.ListenAndServe()
	}
	if err != nil {
		slog.Error("webhook adapter failed", "error", err)
		os.Exit(1)
	}
}
