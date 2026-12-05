// Command pixsheaf-api is the public API and web UI of Pixsheaf.
//
// Usage:
//
//	pixsheaf-api [serve]   run the server (default)
//	pixsheaf-api healthcheck
//	pixsheaf-api version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/benerages/pixsheaf/internal/config"
	"github.com/benerages/pixsheaf/internal/httpapi"
	"github.com/benerages/pixsheaf/internal/jobs"
	"github.com/benerages/pixsheaf/internal/transport"
	"github.com/benerages/pixsheaf/internal/ui"
	"github.com/benerages/pixsheaf/internal/version"
)

const (
	shutdownTimeout = 30 * time.Second
	sweepInterval   = 5 * time.Second
	// transferAllowance is added to the job timeout for the lease: the
	// worker also has to receive the input and send the output.
	transferAllowance = 30 * time.Second
	// uploadsPerClient bounds the parallel uploads of one client; the web
	// UI sends three at a time and retries on 503.
	uploadsPerClient = 3
)

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		os.Exit(serve())
	case "healthcheck":
		os.Exit(healthcheck())
	case "version":
		fmt.Println(version.Version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (want serve, healthcheck, version)\n", cmd)
		os.Exit(2)
	}
}

func serve() int {
	cfg, err := config.Load(os.Environ())
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	manager, err := jobs.New(cfg.TmpDir, jobLimits(cfg))
	if err != nil {
		logger.Error("job storage", "dir", cfg.TmpDir, "err", err)
		return 1
	}
	defer func() { _ = manager.Close() }()
	go manager.Run(ctx, sweepInterval)

	ln, err := transport.Listen(ctx, cfg.SocketPath)
	if err != nil {
		logger.Error("internal socket", "path", cfg.SocketPath, "err", err)
		return 1
	}
	internal := transport.NewServer(manager)
	requests := &httpapi.RequestStats{}
	public := httpapi.New(cfg.ListenAddr, ui.FS(), logger, httpapi.Options{
		Jobs:              manager,
		MaxWatermarkBytes: cfg.MaxWatermarkKB << 10,
		TrustedProxies:    cfg.TrustedProxies,
		RequestsPerMinute: cfg.RequestsPerMinute,
		Requests:          requests,
	})

	errc := make(chan error, 3)
	go func() { errc <- internal.Serve(ln) }()
	go func() { errc <- public.ListenAndServe() }()
	var metrics *http.Server
	if cfg.MetricsAddr != "" {
		metrics = httpapi.NewMetrics(cfg.MetricsAddr, manager, requests)
		go func() { errc <- metrics.ListenAndServe() }()
		logger.Info("metrics enabled", "listen", cfg.MetricsAddr)
	}
	logger.Info("started", "version", version.Version, "listen", cfg.ListenAddr, "socket", cfg.SocketPath)

	exitCode := 0
	select {
	case <-ctx.Done():
		logger.Info("shutting down")
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server stopped", "err", err)
			exitCode = 1
		}
	}

	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	_ = public.Shutdown(sctx)
	if metrics != nil {
		_ = metrics.Shutdown(sctx)
	}
	// Closing the manager ends the workers' long polls, so the internal
	// server can shut down without waiting for them. Results of files that
	// are still running are lost with the in-memory jobs anyway.
	_ = manager.Close()
	_ = internal.Shutdown(sctx)
	_ = os.Remove(cfg.SocketPath)
	return exitCode
}

func jobLimits(cfg config.Config) jobs.Limits {
	return jobs.Limits{
		MaxUploadBytes:   int64(cfg.MaxUploadMB) << 20,
		MaxJobBytes:      int64(cfg.MaxJobMB) << 20,
		MaxFiles:         cfg.MaxFiles,
		MaxOutputBytes:   int64(cfg.MaxOutputMB) << 20,
		MaxInputPixels:   cfg.MaxInputPixels,
		MaxOutputPixels:  cfg.MaxOutputPixels,
		MaxFrames:        cfg.MaxFrames,
		MaxConcurrency:   cfg.MaxConcurrency,
		MaxQueued:        cfg.MaxQueue,
		MaxJobs:          cfg.MaxJobs,
		MaxStoredBytes:   int64(cfg.MaxStoreMB) << 20,
		MaxJobsPerClient: cfg.MaxJobsPerClient,
		// One full batch always fits into a client's share of the queue.
		MaxUploadsPerClient: uploadsPerClient,
		MaxQueuedPerClient:  cfg.MaxFiles,
		MaxArchiveBytes:     int64(cfg.MaxArchiveMB) << 20,
		MaxArchiveEntries:   cfg.MaxArchiveEntries,
		DisabledFormats:     cfg.DisabledFormats,
		TTL:                 cfg.JobTTL,
		LeaseTimeout:        cfg.JobTimeout + transferAllowance,
	}
}

// healthcheck is used as the container health check; the image has no curl.
func healthcheck() int {
	cfg, err := config.Load(os.Environ())
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+cfg.LocalAddr()+"/healthz", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "unhealthy:", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy: status", resp.StatusCode)
		return 1
	}
	return 0
}
