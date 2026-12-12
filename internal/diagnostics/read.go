package diagnostics

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type filters struct {
	conditions []string
	args       []any
}

func (f *filters) add(condition string, args ...any) {
	f.conditions = append(f.conditions, condition)
	f.args = append(f.args, args...)
}

func (f filters) where() string {
	if len(f.conditions) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(f.conditions, " AND ")
}

func (f *filters) timeBounds(r *http.Request, lowerColumn, upperColumn string) error {
	query := r.URL.Query()
	var from, to time.Time
	var err error
	if value := query.Get("from"); value != "" {
		from, err = parseTime(value)
		if err != nil {
			return err
		}
		f.add(lowerColumn+" ?", from.UnixNano())
	}
	if value := query.Get("to"); value != "" {
		to, err = parseTime(value)
		if err != nil {
			return err
		}
		f.add(upperColumn+" ?", to.UnixNano())
	}
	if !from.IsZero() && !to.IsZero() && !from.Before(to) {
		return fail(400, "invalid_time", "from must precede to")
	}
	return nil
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	id := r.PathValue("id")
	if err := ensureInstallation(ctx, q, id); err != nil {
		return err
	}
	var f filters
	f.add("s.installation_id = ?", id)
	if kind := r.URL.Query().Get("kind"); kind != "" {
		if !slices.Contains([]string{"foreground", "background", "safe_mode"}, kind) {
			return fail(400, "invalid_filter", "invalid session kind")
		}
		f.add("s.kind = ?", kind)
	}
	if buildID := r.URL.Query().Get("buildId"); buildID != "" {
		f.add("s.build_id = ?", buildID)
	}
	if err := f.timeBounds(r, "s.last_at >=", "s.first_at <"); err != nil {
		return err
	}
	return scanPage(ctx, w, r, q, `SELECT s.id, s.kind, s.started_at, s.device, s.first_at, s.last_at,
		s.application_id, s.build_id, b.variant, b.version_code, b.version_name,
		(SELECT COUNT(*) FROM records r WHERE r.installation_id = s.installation_id AND r.session_id = s.id)
		FROM sessions s JOIN builds b ON b.application_id = s.application_id AND b.build_id = s.build_id`+
		f.where()+" ORDER BY s.started_at DESC, s.id", f.args, scanSession)
}

func scanSession(row scanner) (session, error) {
	var s session
	var started, first, last int64
	var device sql.NullString
	err := row.Scan(&s.ID, &s.Kind, &started, &device, &first, &last, &s.Build.ApplicationID,
		&s.Build.BuildID, &s.Build.Variant, &s.Build.VersionCode, &s.Build.VersionName, &s.RecordCount)
	if _, applicationID, scoped := strings.Cut(s.Build.ApplicationID, "/"); scoped {
		s.Build.ApplicationID = applicationID
	}
	s.StartedAt, s.FirstAt, s.LastAt = instant(started), instant(first), instant(last)
	if device.Valid {
		s.Device = json.RawMessage(device.String)
	}
	return s, err
}

func (s *Server) listRecords(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	id := r.PathValue("id")
	if err := ensureInstallation(ctx, q, id); err != nil {
		return err
	}
	query := r.URL.Query()
	var f filters
	f.add("installation_id = ?", id)
	if types := query.Get("type"); types != "" {
		selected := strings.Split(types, ",")
		if !validTypes(selected) {
			return fail(400, "invalid_filter", "invalid record types")
		}
		args := make([]any, 0, len(selected))
		for _, typ := range selected {
			args = append(args, typ)
		}
		f.add("kind IN ("+strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")+")", args...)
	}
	for param, column := range map[string]string{
		"sessionId": "session_id", "tag": "tag", "level": "level", "recordId": "id",
		"eventName": "event_name", "operationId": "operation_id", "buildId": "build_id",
	} {
		if value := query.Get(param); value != "" {
			if !validIndexText(value, 256) {
				return fail(400, "invalid_filter", "invalid "+param)
			}
			f.add(column+" = ?", value)
		}
	}
	if message := query.Get("q"); message != "" {
		if !validIndexText(message, 512) {
			return fail(400, "invalid_filter", "invalid message search")
		}
		escaped := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(message))
		f.add("message_folded LIKE ? ESCAPE '!'", "%"+escaped+"%")
	}
	if err := f.timeBounds(r, "device_at >=", "device_at <"); err != nil {
		return err
	}
	order := " ORDER BY seq DESC"
	if query.Get("order") == "asc" {
		order = " ORDER BY seq ASC"
	}
	if before := query.Get("beforeSequence"); before != "" {
		sequence, err := strconv.ParseInt(before, 10, 64)
		if err != nil || sequence < 1 {
			return fail(400, "invalid_filter", "invalid beforeSequence")
		}
		f.add("seq < ?", sequence)
	}
	if after := query.Get("afterSequence"); after != "" {
		sequence, err := strconv.ParseInt(after, 10, 64)
		if err != nil || sequence < 1 {
			return fail(400, "invalid_filter", "invalid afterSequence")
		}
		f.add("seq > ?", sequence)
		order = " ORDER BY seq ASC"
	}
	return scanPage(ctx, w, r, q, `SELECT content, received_at, retrace_status, restored_stack, retrace_error FROM records`+
		f.where()+order, f.args, scanRecord)
}

func scanRecord(row scanner) (recordView, error) {
	var view recordView
	var content string
	var received int64
	err := row.Scan(&content, &received, &view.RetraceStatus, &view.RestoredStack, &view.RetraceError)
	if err != nil {
		return view, err
	}
	view.ReceivedAt = instant(received)
	return view, json.Unmarshal([]byte(content), &view.record)
}

type auditEntry struct {
	ID         string          `json:"id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	OccurredAt time.Time       `json:"occurredAt"`
	Details    json.RawMessage `json:"details"`
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	id := r.PathValue("id")
	if err := ensureInstallation(ctx, q, id); err != nil {
		return err
	}
	return scanPage(ctx, w, r, q, `SELECT id, actor, action, occurred_at, details FROM audit
		WHERE installation_id = ? ORDER BY occurred_at DESC, id`, []any{id}, func(row scanner) (auditEntry, error) {
		var entry auditEntry
		var stamp int64
		var details string
		err := row.Scan(&entry.ID, &entry.Actor, &entry.Action, &stamp, &details)
		entry.OccurredAt, entry.Details = instant(stamp), json.RawMessage(details)
		return entry, err
	})
}
