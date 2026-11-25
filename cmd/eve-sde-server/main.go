// Command eve-sde-server serves EVE Online's static data export over HTTP
// from a pack baked into the image, for the other services of the cluster.
//
// Every flag can also be set with the environment variable shown in its
// help text; flags win over the environment.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/dedo1911/eve-sde-server/internal/config"
	"github.com/dedo1911/eve-sde-server/internal/geo"
	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/pack"
	"github.com/dedo1911/eve-sde-server/internal/server"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	env := &config.Env{}
	var (
		listen        = flag.String("listen", env.String("LISTEN_ADDR", ":8080"), "API address (LISTEN_ADDR)")
		admin         = flag.String("admin", env.String("ADMIN_ADDR", ":9090"), "health and metrics address (ADMIN_ADDR)")
		packPath      = flag.String("pack", env.String("PACK_PATH", "/data/sde.pack"), "SDE pack (PACK_PATH)")
		maxBatch      = flag.Int("max-batch", env.Int("MAX_BATCH", server.DefaultMaxBatch), "keys per batch request (MAX_BATCH)")
		logLevel      = flag.String("log-level", env.String("LOG_LEVEL", "info"), "debug, info, warn or error (LOG_LEVEL)")
		shutdownDelay = flag.Duration("shutdown-delay", env.Duration("SHUTDOWN_DELAY", 5*time.Second), "wait after SIGTERM before closing listeners (SHUTDOWN_DELAY)")
		showVersion   = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if env.Err != nil {
		return env.Err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		return fmt.Errorf("log-level: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	memLimit, memSource := config.SetMemoryLimit()
	log.Info("memory limit", "go_limit_bytes", memLimit, "source", memSource)

	start := time.Now()
	p, err := pack.Open(*packPath)
	if err != nil {
		return err
	}
	defer p.Close()
	ix, err := index.Build(p)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	ix.OnBuild = func(kind, table, field string, took time.Duration) {
		log.Info("index built", "kind", kind, "table", table, "field", field, "took_ms", took.Milliseconds())
	}
	m, err := geo.Build(p, ix)
	if err != nil {
		return fmt.Errorf("map: %w", err)
	}
	log.Info("pack loaded",
		"path", *packPath, "bytes", p.FileSize(), "tables", len(p.Tables()), "records", p.Records(),
		"sde_release", p.Release.Release, "sde_build", p.BuildNumber, "sde_release_date", p.ReleaseDate,
		"took_ms", time.Since(start).Milliseconds(), "version", version)

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	srv, err := server.New(server.Options{
		Pack:     p,
		Index:    ix,
		Map:      m,
		Logger:   log,
		Registry: reg,
		Version:  version,
		MaxBatch: *maxBatch,
	})
	if err != nil {
		return err
	}

	var ready atomic.Bool
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	adminMux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	adminMux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	api := &http.Server{
		Addr:              *listen,
		Handler:           srv,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// A whole-table dump of mapMoons is 200 MB.
		WriteTimeout:   5 * time.Minute,
		IdleTimeout:    5 * time.Minute,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	adminSrv := &http.Server{
		Addr:              *admin,
		Handler:           adminMux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Bind both ports before reporting anything: a port in use must fail
	// the start, not show up later as a background error.
	apiLn, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	adminLn, err := net.Listen("tcp", *admin)
	if err != nil {
		apiLn.Close()
		return err
	}
	errc := make(chan error, 2)
	go func() { errc <- serve(api, apiLn) }()
	go func() { errc <- serve(adminSrv, adminLn) }()
	ready.Store(true)
	log.Info("listening", "addr", apiLn.Addr().String(), "admin", adminLn.Addr().String())
	// Build the indexes most clients use while the first requests come in;
	// a request needing one that is still building waits for it.
	go func() {
		start := time.Now()
		if err := ix.Warm(index.DefaultWarm); err != nil {
			log.Warn("index warm-up", "err", err)
		}
		srv.ObserveWarmup(time.Since(start))
		log.Info("indexes warm", "indexes", ix.Built(), "took_ms", time.Since(start).Milliseconds())
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errc:
		return err
	case s := <-sig:
		log.Info("shutting down", "signal", s.String())
	}

	// Fail readiness first so Kubernetes stops sending traffic, then drain.
	ready.Store(false)
	time.Sleep(*shutdownDelay)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err = api.Shutdown(ctx)
	adminSrv.Shutdown(ctx)
	return err
}

func serve(s *http.Server, ln net.Listener) error {
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
