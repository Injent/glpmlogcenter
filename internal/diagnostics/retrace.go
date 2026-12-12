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

// Check runs a real mapping through the same command and environment as the worker.
func (r Retracer) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := r.restore(ctx, []byte("example.Demo -> a:\n    void run() -> b\n"), "java.lang.Exception\n    at a.b(SourceFile:1)\n")
	if err != nil {
		return err
	}
	if !strings.Contains(result, "example.Demo.run(") {
		return errors.New("unexpected Retrace output")
	}
	return nil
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
	// A conflicting local Java configuration must not affect the managed runtime.
	if r.Binary == "" {
		cmd.Env = []string{"JAVA_HOME=" + filepath.Dir(filepath.Dir(r.Java)), "LANG=C.UTF-8"}
		for _, name := range []string{"PATH", "HOME", "TMPDIR", "SystemRoot"} {
			if v, ok := os.LookupEnv(name); ok {
				cmd.Env = append(cmd.Env, name+"="+v)
			}
		}
		cmd.Args = append([]string{cmd.Args[0], "-Dfile.encoding=UTF-8"}, cmd.Args[1:]...)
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
		projectProcessed, projectErr := s.retraceProjectNext(ctx, retracer)
		if projectErr != nil && ctx.Err() == nil {
			slog.Error("project retrace failed", "error", projectErr)
		}
		if (!processed && !projectProcessed) || err != nil || projectErr != nil {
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
	var installationID, projectID, userID, recordID, content string
	var mapping []byte
	err := q.row(ctx, `SELECT r.installation_id, COALESCE(i.project_id,''),i.user_id, r.id, r.content, b.mapping
		FROM records r JOIN builds b ON r.application_id = b.application_id AND r.build_id = b.build_id
		JOIN installations i ON i.id = r.installation_id
		WHERE (r.retrace_status = 'pending' AND b.mapping_sha IS NULL)
			OR (? AND r.retrace_status IN ('pending', 'mapping_missing') AND b.mapping_sha IS NOT NULL)
		ORDER BY r.received_at, r.installation_id, r.seq LIMIT 1`, retracer.configured()).Scan(&installationID, &projectID, &userID, &recordID, &content, &mapping)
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
		if err == nil {
			s.events.publish(logTopic{"installation", installationID}, logTopic{"user", scopedUser(projectID, userID)})
		}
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
	if err == nil {
		s.events.publish(logTopic{"installation", installationID}, logTopic{"user", scopedUser(projectID, userID)})
	}
	return true, err
}

func (s *Server) retraceProjectNext(ctx context.Context, retracer Retracer) (bool, error) {
	q := s.store.read()
	var projectID, logID, original string
	var mapping []byte
	err := q.row(ctx, `SELECT t.project_id, t.log_id, t.original_stack, b.mapping
		FROM project_log_stacks t JOIN builds b ON t.application_id = b.application_id AND t.build_id = b.build_id
		WHERE (? AND t.retrace_status IN ('pending', 'mapping_missing') AND b.mapping_sha IS NOT NULL)
			OR (t.retrace_status = 'pending' AND b.mapping_sha IS NULL)
		ORDER BY t.project_id, t.log_id LIMIT 1`, retracer.configured()).Scan(&projectID, &logID, &original, &mapping)
	if absent(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state := mappingMiss
	var restored *string
	if mapping != nil {
		stack, err := retracer.restore(ctx, mapping, original)
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil {
			state = retraceFailed
		} else {
			state, restored = deobfuscated, &stack
		}
	}
	_, err = q.exec(ctx, `UPDATE project_log_stacks SET retrace_status = ?, restored_stack = ?
		WHERE project_id = ? AND log_id = ? AND retrace_status IN ('pending', 'mapping_missing')`,
		state, restored, projectID, logID)
	if err == nil {
		s.events.publish(logTopic{"project", projectID})
	}
	return true, err
}
