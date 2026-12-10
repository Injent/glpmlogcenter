package diagnostics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

type Retracer struct {
	Binary string
	Java   string
	Jar    string
}

func (r Retracer) configured() bool {
	return r.Binary != "" || r.Jar != ""
}

func (r Retracer) restore(ctx context.Context, mapping []byte, stack string) (string, error) {
	dir, err := os.MkdirTemp("", "logcenter-retrace-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	mapPath, tracePath := filepath.Join(dir, "mapping.txt"), filepath.Join(dir, "stack.txt")
	if err := os.WriteFile(mapPath, mapping, 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(tracePath, []byte(stack), 0600); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if r.Binary != "" {
		cmd = exec.CommandContext(ctx, r.Binary, mapPath, tracePath)
	} else {
		cmd = exec.CommandContext(ctx, r.Java, "-cp", r.Jar, "com.android.tools.r8.retrace.Retrace", mapPath, tracePath)
	}
	stdout, stderr := &boundedOutput{limit: 2 * 1024 * 1024}, &boundedOutput{limit: 64 * 1024}
	cmd.Stdout, cmd.Stderr, cmd.Dir = stdout, stderr, dir
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		message = strings.NewReplacer(mapPath, "mapping.txt", tracePath, "stack.txt", "\x00", "").Replace(message)
		if message != "" {
			return "", fmt.Errorf("R8 Retrace: %w: %s", err, strings.ToValidUTF8(message[:min(len(message), 2048)], "�"))
		}
		return "", fmt.Errorf("R8 Retrace: %w", err)
	}
	if stdout.exceeded || strings.TrimSpace(stdout.String()) == "" || strings.ContainsRune(stdout.String(), 0) || !utf8.ValidString(stdout.String()) {
		return "", errors.New("R8 Retrace produced invalid or oversized output")
	}
	return stdout.String(), nil
}

type boundedOutput struct {
	buffer   bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedOutput) String() string { return b.buffer.String() }

func (b *boundedOutput) Write(value []byte) (int, error) {
	n := min(len(value), b.limit-b.buffer.Len())
	if n < len(value) {
		b.exceeded = true
	}
	_, _ = b.buffer.Write(value[:n])
	return len(value), nil
}

func (s *Server) RunRetrace(ctx context.Context, retracer Retracer) {
	for ctx.Err() == nil {
		processed, err := s.retraceNext(ctx, retracer)
		if err != nil && ctx.Err() == nil {
			slog.Error("retrace worker failed", "error", err)
		}
		if !processed || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s *Server) retraceNext(ctx context.Context, retracer Retracer) (bool, error) {
	q := s.store.read()
	var installationID, recordID, content string
	var mapping []byte
	err := q.row(ctx, `SELECT r.installation_id, r.id, r.content, b.mapping
		FROM records r JOIN builds b ON r.application_id = b.application_id AND r.build_id = b.build_id
		WHERE (r.retrace_status = 'pending' AND b.mapping_sha IS NULL)
			OR (? AND r.retrace_status IN ('pending', 'mapping_missing') AND b.mapping_sha IS NOT NULL)
		ORDER BY r.received_at, r.installation_id, r.seq LIMIT 1`, retracer.configured()).Scan(&installationID, &recordID, &content, &mapping)
	if absent(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if mapping == nil {
		_, err := q.exec(ctx, `UPDATE records SET retrace_status = 'mapping_missing'
			WHERE installation_id = ? AND id = ? AND retrace_status = 'pending'
			AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.application_id = records.application_id
				AND b.build_id = records.build_id AND b.mapping_sha IS NOT NULL)`, installationID, recordID)
		return true, err
	}

	var record record
	if err := json.Unmarshal([]byte(content), &record); err != nil {
		return false, err
	}
	restored, restoreErr := retracer.restore(ctx, mapping, record.Exception.Stack)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	status := deobfuscated
	var stack, reason any = restored, nil
	if restoreErr != nil {
		status, stack, reason = retraceFailed, nil, restoreErr.Error()
	}
	_, err = q.exec(ctx, `UPDATE records SET retrace_status = ?, restored_stack = ?, retrace_error = ?
		WHERE installation_id = ? AND id = ? AND retrace_status IN ('pending', 'mapping_missing')`,
		status, stack, reason, installationID, recordID)
	return true, err
}
