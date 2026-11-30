//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wujinhjun/ink-commons/internal/localstate"
	"github.com/wujinhjun/ink-commons/internal/web"
)

var (
	buildVersion  = "development"
	buildRevision = "development"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("ink-web", flag.ContinueOnError)
	listen := flags.String("listen", web.DefaultListen, "dashboard listen address")
	data := flags.String("data", "", "private daemon state directory (overrides INK_DATA_DIR)")
	tokenEnv := flags.String("auth-token-env", "INK_WEB_TOKEN", "environment variable containing the dashboard access token")
	secureCookie := flags.Bool("secure-cookie", false, "require HTTPS for session cookies")
	trustedHost := flags.String("trusted-host", "", "exact public Host allowed through a trusted loopback reverse proxy")
	version := flags.Bool("version", false, "print build version and revision")
	tlsCert := flags.String("tls-cert", "", "TLS certificate file (PEM)")
	tlsKey := flags.String("tls-key", "", "TLS private key file (PEM)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *version {
		fmt.Println(buildVersion, buildRevision)
		return nil
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected dashboard arguments")
	}
	if host, port, err := net.SplitHostPort(*listen); err == nil && strings.EqualFold(host, "localhost") {
		*listen = net.JoinHostPort("127.0.0.1", port)
	}
	dir, err := localstate.Directory(*data)
	if err != nil {
		return err
	}
	handler, err := web.New(web.Options{
		Listen: *listen, Socket: filepath.Join(dir, "ink.sock"), Token: os.Getenv(*tokenEnv),
		SecureCookie: *secureCookie, TrustedHost: *trustedHost, Assets: assets(),
		Version: buildVersion, Revision: buildRevision, TLSCert: *tlsCert, TLSKey: *tlsKey,
	})
	if err != nil {
		return fmt.Errorf("configure ink-web: %w (token environment variable: %s)", err, *tokenEnv)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer listener.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		<-ctx.Done()
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(deadline); err != nil {
			_ = server.Close()
		}
	}()
	log.Printf("Ink Commons dashboard listening on %s", listener.Addr())
	if *tlsCert != "" {
		err = server.ServeTLS(listener, *tlsCert, *tlsKey)
	} else {
		err = server.Serve(listener)
	}
	stop()
	<-shutdown
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
