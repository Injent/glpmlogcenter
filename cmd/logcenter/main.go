package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"logcenter/internal/diagnostics"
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
	retracer, err := retraceConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		api.RunRetrace(ctx, retracer)
	}()

	staticDir := env("WEB_DIR", "web/dist")
	web := http.FileServer(http.Dir(staticDir))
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
			w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; object-src 'none'; frame-ancestors 'none'")
			if r.URL.Path == "/" {
				if _, err := os.Stat(filepath.Join(staticDir, "index.html")); err != nil {
				http.Error(w, "The console has not been built. Run npm run build in web/.", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Cache-Control", "no-cache")
			}
			web.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       90 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 * 1024,
	}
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

func retraceConfig() (diagnostics.Retracer, error) {
	cfg := diagnostics.Retracer{Binary: os.Getenv("RETRACE_BIN"), Java: env("JAVA_BIN", "java"), Jar: os.Getenv("RETRACE_JAR")}
	var err error
	switch {
	case cfg.Binary != "" && cfg.Jar != "":
		return cfg, errors.New("configure either RETRACE_BIN or RETRACE_JAR")
	case cfg.Binary != "":
		cfg.Binary, err = exec.LookPath(cfg.Binary)
		if err == nil {
			cfg.Binary, err = filepath.Abs(cfg.Binary)
		}
	case cfg.Jar != "":
		cfg.Jar, err = filepath.Abs(cfg.Jar)
		if err == nil {
			_, err = os.Stat(cfg.Jar)
		}
		if err == nil {
			cfg.Java, err = exec.LookPath(cfg.Java)
		}
		if err == nil {
			cfg.Java, err = filepath.Abs(cfg.Java)
		}
	}
	if err != nil {
		return cfg, fmt.Errorf("configure R8 Retrace: %w", err)
	}
	return cfg, nil
}
