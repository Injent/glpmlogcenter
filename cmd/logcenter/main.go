package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"logcenter/internal/diagnostics"
	"logcenter/web"
)

var buildRevision = "development"

func main() {
	if err := run(); err != nil {
		slog.Error("logcenter stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	config, err := authConfig()
	if err != nil {
		return err
	}
	sqlitePath, err := filepath.Abs(env("SQLITE_PATH", "data/logcenter.db"))
	if err != nil {
		return err
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		if err := os.MkdirAll(filepath.Dir(sqlitePath), 0700); err != nil {
			return err
		}
	}
	initCtx, cancelInit := context.WithTimeout(context.Background(), 20*time.Second)
	store, err := diagnostics.OpenStore(initCtx, databaseURL, sqlitePath)
	cancelInit()
	if err != nil {
		return err
	}
	defer store.Close()

	api, err := diagnostics.NewServer(store, config)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		runRetrace(ctx, api, filepath.Join(filepath.Dir(sqlitePath), "retrace"))
	}()

	assets := web.Assets()
	if dir := os.Getenv("WEB_DIR"); dir != "" {
		assets = os.DirFS(dir)
	}
	console := http.FileServerFS(assets)
	server := &http.Server{
		Addr: env("LISTEN_ADDR", "127.0.0.1:8080"),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-LogCenter-Revision", buildRevision)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")
			if strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/healthz" {
				api.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; font-src 'self' data:; script-src 'self'; object-src 'none'; frame-ancestors 'none'")
			path := r.URL.Path
			if path == "/" || path == "/tracking" || path == "/installations" || path == "/builds" || path == "/settings" ||
				strings.HasPrefix(path, "/tracking/") || strings.HasPrefix(path, "/installations/") ||
				strings.HasPrefix(path, "/projects/") {
				index, err := fs.ReadFile(assets, "index.html")
				if err != nil {
					http.Error(w, "Console unavailable", http.StatusServiceUnavailable)
					return
				}
				// The proxy strips the mount prefix. Climb only the SPA route directories.
				if depth := strings.Count(path, "/") - 1; depth > 0 {
					base := strings.Repeat("../", depth)
					index = bytes.Replace(index, []byte(`<base href="./">`), []byte(`<base href="`+base+`">`), 1)
				}
				w.Header().Set("Cache-Control", "no-cache")
				http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index))
				return
			}
			console.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       90 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 * 1024,
	}
	server.RegisterOnShutdown(api.CloseStreams)
	result := make(chan error, 1)
	go func() {
		slog.Info("logcenter listening", "address", server.Addr, "postgresql", databaseURL != "")
		result <- server.ListenAndServe()
	}()
	select {
	case err = <-result:
		stop()
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = server.Shutdown(shutdown)
		cancel()
		if err != nil {
			_ = server.Close()
		}
	}
	<-workerDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
