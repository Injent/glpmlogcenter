package diagnostics

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type project struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type projectKey struct {
	Key string `json:"key"`
}

func scanProject(row scanner) (project, error) {
	var p project
	var created int64
	err := row.Scan(&p.ID, &p.Name, &created)
	p.CreatedAt = instant(created)
	return p, err
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request, _ principal) error {
	return scanPage(r.Context(), w, r, s.store.read(), "SELECT id, name, created_at FROM projects ORDER BY name, id", nil, scanProject)
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request, _ principal) error {
	var input struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, 4<<10, &input); err != nil {
		return err
	}
	name := strings.TrimSpace(input.Name)
	if !containsText(name, 320) || utf8.RuneCountInString(name) > 80 {
		return fail(400, "invalid_project_name", "project name must contain 1 to 80 characters")
	}

	p := project{ID: id(), Name: name, CreatedAt: s.now()}
	var key string
	err := s.store.write(r.Context(), projectLock(p.ID), func(q querySet) error {
		ctx := r.Context()
		result, err := q.exec(ctx, `INSERT INTO projects (id, name, ingest_key_hash, created_at)
			VALUES (?, ?, '', ?) ON CONFLICT (name) DO NOTHING`, p.ID, p.Name, p.CreatedAt.UnixNano())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fail(409, "project_name_exists", "a project with that name already exists")
		}
		key, err = s.saveProjectKey(ctx, q, p.ID, projectLogKey)
		if err != nil {
			return err
		}
		_, err = s.saveProjectKey(ctx, q, p.ID, projectMappingKey)
		return err
	})
	if err != nil {
		return err
	}
	return writeJSON(w, 201, struct {
		project
		projectKey
	}{p, projectKey{key}})
}

func projectLock(projectID string) string { return "project:" + projectID }

func ensureProject(ctx context.Context, q querySet, projectID string) error {
	var found string
	return notFound(q.row(ctx, "SELECT id FROM projects WHERE id = ?", projectID).Scan(&found), "project")
}

func projectBuildPrefix(projectID string) string { return projectID + "/" }

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, projectID := r.Context(), r.PathValue("projectId")
	var input struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, 4096, &input); err != nil {
		return err
	}
	err := s.store.write(ctx, projectLock(projectID), func(q querySet) error {
		var name string
		stmt := "SELECT name FROM projects WHERE id=?"
		if q.postgres {
			stmt += " FOR UPDATE"
		}
		if err := q.row(ctx, stmt, projectID).Scan(&name); err != nil {
			return notFound(err, "project")
		}
		if input.Name != name {
			return fail(422, "project_name_mismatch", "project name does not match")
		}
		for _, table := range []string{"command_records", "receipts", "tracking_installations", "records", "sessions", "policies", "audit", "commands"} {
			if _, err := q.exec(ctx, "DELETE FROM "+table+" WHERE installation_id IN (SELECT id FROM installations WHERE project_id=?)", projectID); err != nil {
				return err
			}
		}
		for _, statement := range []string{
			"DELETE FROM installations WHERE project_id=?",
			"DELETE FROM tracked_users WHERE project_id=?",
			"DELETE FROM project_log_stacks WHERE project_id = ?",
			"DELETE FROM project_logs WHERE project_id = ?",
			"DELETE FROM project_access_keys WHERE project_id = ?",
		} {
			if _, err := q.exec(ctx, statement, projectID); err != nil {
				return err
			}
		}
		if _, err := q.exec(ctx, "DELETE FROM mapping_blobs WHERE scope=?", projectBuildPrefix(projectID)); err != nil {
			return err
		}
		if _, err := q.exec(ctx, "DELETE FROM builds WHERE application_id LIKE ?", projectBuildPrefix(projectID)+"%"); err != nil {
			return err
		}
		_, err := q.exec(ctx, "DELETE FROM projects WHERE id = ?", projectID)
		return err
	})
	if err != nil {
		return err
	}
	s.events.publish(logTopic{"project", projectID})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type projectLogInput struct {
	ID      string          `json:"id,omitempty"`
	At      *time.Time      `json:"at,omitempty"`
	Level   string          `json:"level"`
	Tag     string          `json:"tag,omitempty"`
	Message string          `json:"message"`
	Fields  json.RawMessage `json:"fields,omitempty"`
	Build   *buildMeta      `json:"build,omitempty"`
	Stack   string          `json:"stack,omitempty"`
}

type projectLog struct {
	ID            string          `json:"id"`
	At            time.Time       `json:"at"`
	ReceivedAt    time.Time       `json:"receivedAt"`
	Level         string          `json:"level"`
	Tag           string          `json:"tag"`
	Message       string          `json:"message"`
	Fields        json.RawMessage `json:"fields"`
	Stack         *string         `json:"stack,omitempty"`
	RestoredStack *string         `json:"restoredStack,omitempty"`
	RetraceStatus *string         `json:"retraceStatus,omitempty"`
}

func (s *Server) ingestProjectLogs(w http.ResponseWriter, r *http.Request, p principal) error {
	var input projectLogInput
	if err := readJSON(w, r, 128<<10, &input); err != nil {
		return err
	}
	input.Level = strings.ToUpper(input.Level)
	if (input.ID != "" && !identifier.MatchString(input.ID)) || (input.At != nil && !validTime(*input.At)) ||
		!slices.Contains(levels, input.Level) || !containsText(input.Message, 64<<10) ||
		!validIndexText(input.Tag, 256) || !normalizeObject(&input.Fields, true) ||
		(input.Build != nil && !input.Build.valid()) || (input.Stack != "" &&
		(input.Build == nil || !containsText(input.Stack, 48<<10))) {
		return fail(400, "invalid_project_log", "invalid log ID, timestamp, level, message, tag or fields")
	}

	now := s.now()
	at := now
	if input.At != nil {
		at = input.At.UTC()
		input.At = &at
	}
	if input.ID == "" {
		input.ID = id()
	}
	digest := fingerprint([]byte(encode(input)))
	fields := input.Fields
	if len(fields) == 0 {
		fields = json.RawMessage("{}")
	}

	ctx := r.Context()
	status := http.StatusCreated
	err := s.store.write(ctx, projectLock(p.Subject), func(q querySet) error {
		if err := checkProjectKey(ctx, q, p, projectLogKey); err != nil {
			return err
		}
		result, err := q.exec(ctx, `INSERT INTO project_logs
			(project_id, id, occurred_at, received_at, level, message, message_folded, tag, fields, fingerprint)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (project_id, id) DO NOTHING`,
			p.Subject, input.ID, at.UnixNano(), now.UnixNano(), input.Level, input.Message,
			strings.ToLower(input.Message), input.Tag, string(fields), digest)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted != 0 {
			if input.Stack == "" {
				return nil
			}
			build := *input.Build
			build.ApplicationID = projectBuildPrefix(p.Subject) + build.ApplicationID
			if err := ensureBuild(ctx, q, build, now); err != nil {
				return err
			}
			_, err := q.exec(ctx, `INSERT INTO project_log_stacks
				(project_id, log_id, application_id, build_id, original_stack, retrace_status)
				VALUES (?, ?, ?, ?, ?, ?)`, p.Subject, input.ID, build.ApplicationID, build.BuildID, input.Stack, pending)
			return err
		}
		var stored string
		var received int64
		err = q.row(ctx, `SELECT fingerprint, received_at FROM project_logs
			WHERE project_id = ? AND id = ?`, p.Subject, input.ID).Scan(&stored, &received)
		if err != nil {
			return err
		}
		if stored != digest {
			return fail(409, "project_log_conflict", "a different log already uses this ID")
		}
		now = instant(received)
		status = http.StatusOK
		return nil
	})
	if err != nil {
		return err
	}
	if status == http.StatusCreated {
		s.events.publish(logTopic{"project", p.Subject})
	}

	return writeJSON(w, status, map[string]any{"id": input.ID, "receivedAt": now})
}

func (s *Server) listProjectLogs(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	projectID := r.PathValue("projectId")
	if err := ensureProject(ctx, q, projectID); err != nil {
		return err
	}
	var f filters
	f.add("l.project_id = ?", projectID)
	if userID := r.URL.Query().Get("userId"); userID != "" {
		if !validIndexText(userID, 1024) {
			return fail(400, "invalid_filter", "invalid userId")
		}
		if q.postgres {
			f.add("CAST(l.fields AS jsonb) -> 'userId' = to_jsonb(CAST(? AS text))", userID)
		} else {
			f.add("json_extract(l.fields, '$.userId') = ?", userID)
		}
	}
	if level := r.URL.Query().Get("level"); level != "" {
		if !slices.Contains(levels, level) {
			return fail(400, "invalid_level", "unknown log level")
		}
		f.add("level = ?", level)
	}
	if message := strings.TrimSpace(r.URL.Query().Get("q")); message != "" {
		if !validIndexText(message, 1024) {
			return fail(400, "invalid_filter", "invalid search text")
		}
		search := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(message))
		f.add("message_folded LIKE ? ESCAPE '!'", "%"+search+"%")
	}
	return scanPage(ctx, w, r, q, `SELECT l.id, l.occurred_at, l.received_at, l.level, l.message, l.tag, l.fields,
		s.original_stack, s.restored_stack, s.retrace_status FROM project_logs l
		LEFT JOIN project_log_stacks s ON s.project_id = l.project_id AND s.log_id = l.id`+
		f.where()+" ORDER BY l.received_at DESC, l.id", f.args, scanProjectLog)
}

func scanProjectLog(row scanner) (projectLog, error) {
	var entry projectLog
	var occurred, received int64
	var fields string
	err := row.Scan(&entry.ID, &occurred, &received, &entry.Level, &entry.Message, &entry.Tag, &fields, &entry.Stack, &entry.RestoredStack, &entry.RetraceStatus)
	entry.At, entry.ReceivedAt = instant(occurred), instant(received)
	entry.Fields = json.RawMessage(fields)
	return entry, err
}
