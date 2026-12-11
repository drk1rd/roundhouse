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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/drk1rd/roundhouse/internal/auth"
	"github.com/drk1rd/roundhouse/internal/config"
	"github.com/drk1rd/roundhouse/internal/server"
	"github.com/drk1rd/roundhouse/internal/shared"
	"github.com/drk1rd/roundhouse/internal/store"
	"github.com/drk1rd/roundhouse/internal/tracing"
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := tracing.Setup(ctx, cfg.Tracing)
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}
	defer func() {
		tctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracing(tctx)
	}()
	if cfg.Tracing.Endpoint != "" {
		log.Info("tracing enabled", "endpoint", cfg.Tracing.Endpoint, "sample_ratio", cfg.Tracing.SampleRatio)
	}

	var opts server.Options
	if u := cfg.Redis.URL.Reveal(); u != "" {
		sc, err := shared.New(u, cfg.Redis.Prefix, log)
		if err != nil {
			log.Error("startup failed", "err", err)
			return 1
		}
		defer sc.Close()
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if err := sc.Ping(pctx); err != nil {
			log.Warn("redis not reachable at startup; continuing (limits fail open, cache misses) until it is", "err", err)
		} else {
			log.Info("shared state in redis enabled")
		}
		cancel()
		opts.Shared = sc
	}
	if url := cfg.Database.URL.Reveal(); url != "" {
		db, err := store.Connect(ctx, url, cfg.Database.MaxConns)
		if err != nil {
			log.Error("startup failed", "err", err)
			return 1
		}
		defer db.Close()
		u := cfg.Usage
		w, err := usage.NewWriter(db, usage.WriterConfig{
			QueueSize: u.QueueSize, BatchSize: u.BatchSize,
			FlushInterval: u.FlushInterval.D(), SpillDir: u.SpillDir,
		}, log)
		if err != nil {
			log.Error("startup failed", "err", err)
			return 1
		}
		opts.DB, opts.Writer = db, w
		// The gateway serves traffic even if the database is down at boot:
		// usage queues, then spills to disk, until migrations succeed.
		go startUsage(ctx, db, w, u.Retention.D(), log)
	} else {
		log.Warn("database.url not set: usage history is not stored (logs and metrics only)")
	}

	srv, err := server.New(cfg, log, opts)
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}
	srv.Start(ctx)
	if every := cfg.Server.SecretsRefresh; config.UsesSecretRefs(*path) && (every == nil || every.D() > 0) {
		d := 5 * time.Minute
		if every != nil {
			d = every.D()
		}
		go refreshSecrets(ctx, srv, *path, d, log)
	}
	hs := server.NewHTTPServer(cfg.Server.Listen, srv.Handler(), log)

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
	if opts.Writer != nil {
		wctx, wcancel := context.WithTimeout(context.Background(), 15*time.Second)
		opts.Writer.Close(wctx)
		wcancel()
	}
	log.Info("stopped")
	return 0
}

// startUsage migrates the database (retrying until it is reachable), runs
// partition maintenance once, then starts the usage writer.
func startUsage(ctx context.Context, db *pgxpool.Pool, w *usage.Writer, retention time.Duration, log *slog.Logger) {
	for attempt := 0; ; attempt++ {
		err := store.Migrate(ctx, db, log)
		if err == nil {
			err = store.Maintain(ctx, db, time.Now(), retention, log)
		}
		if err == nil {
			w.Start()
			log.Info("usage history enabled")
			return
		}
		if ctx.Err() != nil {
			return
		}
		log.Error("database not ready; usage is queued and spilled to disk until it is", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(time.Duration(attempt+1)*5*time.Second, time.Minute)):
		}
	}
}

// refreshSecrets re-reads the config's secret references every interval and
// puts changed provider keys into service.
func refreshSecrets(ctx context.Context, srv *server.Server, path string, every time.Duration, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		fresh, err := config.Load(path)
		if err != nil {
			log.Warn("re-reading secrets failed; keeping the current ones", "err", err)
			continue
		}
		if err := srv.RefreshSecrets(ctx, fresh); err != nil {
			log.Warn("putting re-read secrets into service failed", "err", err)
		}
	}
}
