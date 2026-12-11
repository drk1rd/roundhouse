// Command roundhouse runs the Roundhouse LLM gateway.
//
//	roundhouse [serve] [-config roundhouse.yaml]   run the gateway
//	roundhouse check   [-config roundhouse.yaml]   validate a config and exit
//	roundhouse keygen  [-name service]             make a new virtual key
//	roundhouse healthcheck [-url URL]               probe /healthz (for container health checks)
//	roundhouse version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/server"
	"github.com/drk1rd/roundhouse/internal/usage"
	"github.com/drk1rd/roundhouse/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(args, stderr)
	case "check":
		return check(args, stdout, stderr)
	case "keygen":
		return keygen(args, stdout, stderr)
	case "healthcheck":
		return healthcheck(args, stderr)
	case "version":
		fmt.Fprintf(stdout, "roundhouse %s (%s)\n", version.Version, version.Commit)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	default:
		fmt.Fprintf(stderr, "roundhouse: unknown command %q\n\n%s", cmd, usageText)
		return 2
	}
}

const usageText = `Usage:
  roundhouse [serve] [-config FILE]   run the gateway
  roundhouse check   [-config FILE]   validate a config file
  roundhouse keygen  [-name NAME]     create a virtual key for a client
  roundhouse healthcheck [-url URL]   exit 0 if the gateway is healthy
  roundhouse version

The config file defaults to $ROUNDHOUSE_CONFIG, then ./roundhouse.yaml.
`

func configFlag(fs *flag.FlagSet) *string {
	def := os.Getenv("ROUNDHOUSE_CONFIG")
	if def == "" {
		def = "roundhouse.yaml"
	}
	return fs.String("config", def, "path to the config file")
}

func check(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: invalid\n%v\n", *path, err)
		return 1
	}
	fmt.Fprintf(stdout, "%s: ok (%d providers, %d models, %d virtual keys)\n",
		*path, len(cfg.Providers), len(cfg.Models), len(cfg.VirtualKeys))
	return 0
}

func keygen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "my-service", "name of the client the key is for")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	key, hash, err := auth.Generate()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, `Give this key to %[1]s. It is shown once and is not stored anywhere:

  %[2]s

Add this to virtual_keys in your config:

  - name: %[1]s
    key_sha256: %[3]s
`, *name, key, hash)
	return 0
}

func healthcheck(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	url := fs.String("url", "http://127.0.0.1:8080/healthz", "health endpoint to probe")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *url, nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "unhealthy:", resp.Status)
		return 1
	}
	return 0
}

func serve(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "roundhouse: %v\n", err)
		return 1
	}

	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.Log.Level))
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	srv, err := server.New(cfg, log, usage.LogSink{Log: log})
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}
	hs := server.NewHTTPServer(cfg.Server.Listen, srv.Handler(), log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("roundhouse started", "listen", cfg.Server.Listen, "version", version.Version,
		"providers", len(cfg.Providers), "models", len(cfg.Models), "virtual_keys", len(cfg.VirtualKeys))

	select {
	case err := <-errc:
		log.Error("server stopped", "err", err)
		return 1
	case <-ctx.Done():
	}

	log.Info("shutting down", "timeout", cfg.Server.ShutdownTimeout.D().String())
	srv.Drain()
	sctx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout.D())
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("shutdown did not finish cleanly", "err", err)
		_ = hs.Close()
	}
	log.Info("stopped")
	return 0
}
