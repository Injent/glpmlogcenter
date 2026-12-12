package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"logcenter/internal/diagnostics"
)

// Pins are updated with the release, never downloaded alongside the executable.
const (
	r8URL  = "https://dl.google.com/dl/android/maven2/com/android/tools/r8/9.6.1/r8-9.6.1.jar"
	r8SHA  = "1067d4bb884a065f7a73119e8adbfecfe260d5c53018a4cb4f2592061cbf62a2"
	jreURL = "https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%%2B2/OpenJDK21U-jre_%s_hotspot_21.0.13.1_2.tar.gz"
)

// Eclipse Adoptium release checksums for Temurin 21.0.13.1+2 JRE.
var runtimes = map[string]struct{ platform, sha string }{
	"linux/amd64":  {"x64_linux", "18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0"},
	"linux/arm64":  {"aarch64_linux", "52bc58323d9266538a6361a3cf8365fc1186dd9510d7f33f623681c4aabb7e72"},
	"darwin/amd64": {"x64_mac", "10cee6ba4cd83fd4613a3f0bb3ef9dddd68c68d5f3ccfcc7e456707c9e1eafe0"},
	"darwin/arm64": {"aarch64_mac", "848feb1906c7de79de4f8391636042193fbd46eff86e26299506c4656f62c260"},
}

func runRetrace(ctx context.Context, api *diagnostics.Server, cache string) {
	for ctx.Err() == nil {
		cfg, cleanup, err := prepareRetrace(ctx, cache)
		if err == nil {
			defer cleanup()
			slog.Info("Retrace ready", "java", cfg.Java, "jar", cfg.Jar, "binary", cfg.Binary)
			api.RunRetrace(ctx, cfg)
			return
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("Retrace unavailable, retrying in one minute", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

func prepareRetrace(ctx context.Context, cache string) (diagnostics.Retracer, func(), error) {
	cfg := diagnostics.Retracer{FallbackDir: cache, Binary: os.Getenv("RETRACE_BIN"), Java: os.Getenv("JAVA_BIN"), Jar: os.Getenv("RETRACE_JAR")}
	noop := func() {}
	digest := os.Getenv("RETRACE_JAR_SHA256")
	if cfg.Binary == "" && cfg.Jar == "" {
		local, err := readLocalSettings()
		if err != nil {
			return cfg, noop, err
		}
		for key, dst := range map[string]*string{"RETRACE_BIN": &cfg.Binary, "RETRACE_JAR": &cfg.Jar, "RETRACE_JAR_SHA256": &digest, "JAVA_BIN": &cfg.Java} {
			if *dst == "" && !(key == "JAVA_BIN" && os.Getenv("JAVA_HOME") != "") {
				if *dst, err = local.text(key); err != nil {
					return cfg, noop, err
				}
			}
		}
	}
	if cfg.Binary != "" {
		if cfg.Jar != "" {
			return cfg, noop, errors.New("configure either RETRACE_BIN or RETRACE_JAR")
		}
		if path, err := executable(cfg.Binary); err == nil {
			cfg.Binary = path
			if cfg.Check(ctx) == nil {
				return cfg, noop, nil
			}
		}
		slog.Warn("configured Retrace failed its startup check, using managed R8")
		cfg.Binary = ""
	}
	if cfg.Jar != "" {
		if digest == "" {
			digest = r8SHA
		}
		path, err := filepath.Abs(cfg.Jar)
		if err == nil && verify(path, digest) == nil {
			cfg.Jar = path
		} else {
			slog.Warn("configured Retrace JAR missing or SHA-256 mismatch, using pinned R8")
			cfg.Jar = ""
		}
	}
	if cfg.Jar == "" {
		path, err := artifact(ctx, cache, r8URL, r8SHA, ".jar")
		if err != nil {
			return cfg, noop, err
		}
		cfg.Jar = path
	}
	if cfg.Java == "" {
		if home := os.Getenv("JAVA_HOME"); home != "" {
			cfg.Java = filepath.Join(home, "bin", "java")
		}
	}
	if cfg.Java != "" {
		if path, err := executable(cfg.Java); err == nil {
			cfg.Java = path
			if cfg.Check(ctx) == nil {
				return cfg, noop, nil
			}
		}
		slog.Warn("Java failed the Retrace startup check, using managed JRE")
	}
	target := runtime.GOOS + "/" + runtime.GOARCH
	release, ok := runtimes[target]
	if !ok {
		return cfg, noop, fmt.Errorf("set JAVA_HOME for %s", target)
	}
	archive, err := artifact(ctx, cache, fmt.Sprintf(jreURL, release.platform), release.sha, ".tar.gz")
	if err != nil {
		return cfg, noop, err
	}
	dir, err := os.MkdirTemp(cache, "runtime-")
	if err != nil {
		return cfg, noop, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	cfg.Java, err = extractRuntime(ctx, archive, dir)
	if err == nil {
		err = cfg.Check(ctx)
	}
	if err != nil {
		cleanup()
		return cfg, noop, err
	}
	return cfg, cleanup, nil
}

func executable(path string) (string, error) {
	resolved, err := exec.LookPath(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

func verify(path, expected string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expected) {
		return errors.New("SHA-256 mismatch")
	}
	return nil
}

func artifact(ctx context.Context, cache, url, digest, suffix string) (string, error) {
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(cache, digest+suffix)
	if verify(path, digest) == nil {
		return path, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	client := http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 8 || r.URL.Scheme != "https" {
			return errors.New("invalid download redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.CreateTemp(cache, "download-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	const limit = 96 << 20
	n, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > limit {
		return "", errors.New("Retrace download too large")
	}
	if err = verify(f.Name(), digest); err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	return path, os.Rename(f.Name(), path)
}

// Always unpack the verified archive into a private, fresh directory. Never
// execute a leftover runtime from a previous service process.
func extractRuntime(ctx context.Context, archive, dir string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var java string
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		_, name, ok := strings.Cut(h.Name, "/")
		if !ok || !filepath.IsLocal(name) {
			return "", errors.New("invalid JRE archive path")
		}
		if err = root.MkdirAll(filepath.Dir(name), 0700); err != nil {
			return "", err
		}
		out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|h.FileInfo().Mode()&0100)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(out, tr)
		closeErr := out.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil {
			return "", closeErr
		}
		if name == "bin/java" || name == "Contents/Home/bin/java" {
			java = filepath.Join(dir, name)
		}
	}
	if java == "" {
		return "", errors.New("JRE archive missing bin/java")
	}
	return java, nil
}
