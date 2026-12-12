package diagnostics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const installationColumns = `
	i.id, i.user_id, i.device_id, i.application_id, i.build_id, b.variant, b.version_code, b.version_name,
	i.device, i.last_contact, i.mode, i.revision, i.policy_expires, i.level, i.buffer_bytes, i.retention_seconds,
	i.applied_revision, i.applied_at, i.buffer_from, i.buffer_to, i.buffer_reported_at, p.content
	FROM installations i JOIN builds b ON b.application_id = i.application_id AND b.build_id = i.build_id
	LEFT JOIN policies p ON p.installation_id = i.id AND p.revision = i.applied_revision`

func scanInstallation(row scanner) (installation, error) {
	var i installation
	var device string
	var contact int64
	var expires, applied, from, to, reported sql.NullInt64
	var appliedPolicy sql.NullString
	err := row.Scan(&i.ID, &i.UserID, &i.DeviceID, &i.Build.ApplicationID, &i.Build.BuildID, &i.Build.Variant,
		&i.Build.VersionCode, &i.Build.VersionName, &device, &contact, &i.Policy.Mode, &i.Policy.Revision,
		&expires, &i.Policy.Level, &i.Policy.BufferBytes, &i.Policy.RetentionSeconds, &i.AppliedRevision,
		&applied, &from, &to, &reported, &appliedPolicy)
	if err != nil {
		return i, err
	}
	if projectID, applicationID, scoped := strings.Cut(i.Build.ApplicationID, "/"); scoped {
		i.ProjectID, i.Build.ApplicationID = projectID, applicationID
	}
	i.Device = json.RawMessage(device)
	i.LastContact = instant(contact)
	i.Policy.ExpiresAt = nullableInstant(expires)
	i.AppliedAt = nullableInstant(applied)
	i.BufferReportedAt = nullableInstant(reported)
	if from.Valid && to.Valid {
		i.Buffer = &interval{instant(from.Int64), instant(to.Int64)}
	}
	if appliedPolicy.Valid {
		err = json.Unmarshal([]byte(appliedPolicy.String), &i.AppliedPolicy)
	}
	return i, err
}

func loadInstallation(ctx context.Context, q querySet, id string) (installation, error) {
	i, err := scanInstallation(q.row(ctx, "SELECT "+installationColumns+" WHERE i.id = ?", id))
	return i, notFound(err, "installation")
}

func appInstallation(ctx context.Context, q querySet, id string, p principal) (installation, error) {
	i, err := loadInstallation(ctx, q, id)
	if err != nil {
		return i, err
	}
	if i.UserID != p.Subject || i.DeviceID != p.DeviceID || i.ProjectID != p.ProjectID {
		return i, fail(404, "not_found", "installation was not found")
	}
	return i, nil
}

func (s *Server) register(w http.ResponseWriter, r *http.Request, p principal) error {
	var input struct {
		Build  buildMeta       `json:"build"`
		Device json.RawMessage `json:"device"`
	}
	if err := readJSON(w, r, 128*1024, &input); err != nil {
		return err
	}
	if !input.Build.valid() || !normalizeObject(&input.Device, true) {
		return fail(422, "invalid_installation", "valid build and device metadata are required")
	}
	ctx := r.Context()
	input.Build = input.Build.forProject(p.ProjectID)
	var installationID string
	var created bool
	initial := policy{Mode: localOnly, Revision: 1, Level: "INFO", BufferBytes: 8 * 1024 * 1024, RetentionSeconds: 7 * 86400}
	err := s.store.write(ctx, userLock(scopedUser(p.ProjectID, p.Subject)), func(q querySet) error {
		if err := ensureBuild(ctx, q, input.Build, s.now()); err != nil {
			return err
		}
		now := s.now().UnixNano()
		newID := id()
		err := q.row(ctx, `INSERT INTO installations
			(id, project_id, user_id, device_id, application_id, build_id, device, last_contact, mode, revision, level, buffer_bytes, retention_seconds)
			VALUES (?, NULLIF(?,''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, device_id, application_id) DO UPDATE SET build_id = excluded.build_id,
			device = excluded.device, last_contact = excluded.last_contact RETURNING id`,
			newID, p.ProjectID, p.Subject, p.DeviceID, input.Build.ApplicationID, input.Build.BuildID, encode(input.Device), now,
			initial.Mode, initial.Revision, initial.Level, initial.BufferBytes, initial.RetentionSeconds).Scan(&installationID)
		created = installationID == newID
		if err == nil && created {
			return savePolicy(ctx, q, installationID, initial)
		}
		return err
	})
	if err != nil {
		return err
	}
	s.notifyTrackingList(ctx, p.ProjectID, p.Subject)
	s.events.publishDevice(scopedUser(p.ProjectID, p.Subject), installationID)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	return writeJSON(w, status, map[string]string{"installationId": installationID})
}

type controlResponse struct {
	*uploadSettings
	policy
	Commands         []command `json:"commands"`
	PollAfterSeconds int       `json:"pollAfterSeconds"`
	ServerTime       time.Time `json:"serverTime"`
}

func (s *Server) control(w http.ResponseWriter, r *http.Request, p principal) error {
	query := r.URL.Query()
	var applied int64
	if value := query.Get("appliedRevision"); value != "" {
		var err error
		applied, err = strconv.ParseInt(value, 10, 64)
		if err != nil || applied < 1 {
			return fail(400, "invalid_revision", "appliedRevision must be positive")
		}
	}
	buffer, reportBuffer, err := reportedBuffer(r)
	if err != nil {
		return err
	}
	memory, err := reportedDeviceMemory(r)
	if err != nil {
		return err
	}
	ctx, installationID := r.Context(), r.PathValue("id")
	response := controlResponse{Commands: []command{}, PollAfterSeconds: 900}
	err = s.store.write(ctx, userLock(scopedUser(p.ProjectID, p.Subject)), func(q querySet) error {
		i, err := appInstallation(ctx, q, installationID, p)
		if err != nil {
			return err
		}
		if applied > i.Policy.Revision {
			return fail(400, "invalid_revision", "appliedRevision is ahead of the issued policy")
		}
		now := s.now()
		if err := syncTracking(ctx, q, &i, now); err != nil {
			return err
		}
		stamp := now.UnixNano()
		response.policy, response.ServerTime = i.Policy, now
		response.Mode = i.Policy.effective(now)
		if _, err := q.exec(ctx, "UPDATE installations SET last_contact = ? WHERE id = ?", stamp, installationID); err != nil {
			return err
		}
		if len(memory) > 0 {
			var snapshot map[string]json.RawMessage
			if err := json.Unmarshal(i.Device, &snapshot); err != nil {
				return err
			}
			if snapshot == nil {
				snapshot = make(map[string]json.RawMessage)
			}
			// A report from an older SDK can replace the totals and free space
			// without measuring usage. Clear the previous usage in that case.
			if memory["usedAppRamBytes"] == nil && (memory["appHeapLimitBytes"] != nil || memory["availableAppRamBytes"] != nil) {
				snapshot["usedAppRamBytes"] = nil
			}
			if memory["usedDataBytes"] == nil && (memory["totalDataBytes"] != nil || memory["availableDataBytes"] != nil) {
				snapshot["usedDataBytes"] = nil
			}
			for field, value := range memory {
				snapshot[field] = value
			}
			if _, err := q.exec(ctx, "UPDATE installations SET device = ? WHERE id = ?", encode(snapshot), installationID); err != nil {
				return err
			}
		}
		if applied > i.AppliedRevision {
			if _, err := q.exec(ctx, "UPDATE installations SET applied_revision = ?, applied_at = ? WHERE id = ?", applied, stamp, installationID); err != nil {
				return err
			}
		}
		if reportBuffer {
			var from, to any
			if buffer != nil {
				from, to = buffer.From.UnixNano(), buffer.To.UnixNano()
			}
			if _, err := q.exec(ctx, `UPDATE installations SET buffer_from = ?, buffer_to = ?, buffer_reported_at = ? WHERE id = ?`,
				from, to, stamp, installationID); err != nil {
				return err
			}
		}
		if p.ProjectID != "" {
			response, err = devicePolicy(ctx, q, i, now)
			return err
		}
		if response.Mode != active {
			return nil
		}
		if _, err := q.exec(ctx, `UPDATE commands SET status = ?, updated_at = ?
			WHERE installation_id = ? AND status = ? AND expires_at > ?`, uploading, stamp, installationID, waiting, stamp); err != nil {
			return err
		}
		rows, err := q.rows(ctx, "SELECT "+commandColumns+` WHERE c.installation_id = ?
			AND c.status = ? AND c.expires_at > ? ORDER BY c.created_at, c.id`, installationID, uploading, stamp)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			c, err := scanCommand(rows, now)
			if err != nil {
				return err
			}
			response.Commands = append(response.Commands, c)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	s.notifyTrackingList(ctx, p.ProjectID, p.Subject)
	s.events.publishDevice(scopedUser(p.ProjectID, p.Subject), installationID)
	return writeJSON(w, 200, response)
}

func reportedDeviceMemory(r *http.Request) (map[string]json.RawMessage, error) {
	query := r.URL.Query()
	memory := make(map[string]json.RawMessage)
	for _, field := range []string{"usedAppRamBytes", "appHeapLimitBytes", "availableAppRamBytes", "totalRamBytes",
		"usedDataBytes", "totalDataBytes", "availableDataBytes"} {
		if !query.Has(field) {
			continue
		}
		value, err := strconv.ParseInt(query.Get(field), 10, 64)
		if err != nil || value < 0 {
			return nil, fail(400, "invalid_device_memory", "memory measurements must be non-negative byte counts")
		}
		memory[field] = json.RawMessage(strconv.FormatInt(value, 10))
	}
	return memory, nil
}

func reportedBuffer(r *http.Request) (*interval, bool, error) {
	query := r.URL.Query()
	from, to := query.Get("bufferFrom"), query.Get("bufferTo")
	if query.Get("bufferEmpty") == "true" && from == "" && to == "" {
		return nil, true, nil
	}
	if !query.Has("bufferEmpty") && from == "" && to == "" {
		return nil, false, nil
	}
	buffer := &interval{}
	var err error
	if query.Has("bufferEmpty") {
		return nil, false, fail(400, "invalid_buffer", "provide bufferEmpty=true or bufferFrom and bufferTo")
	}
	buffer.From, err = parseTime(from)
	if err != nil {
		return nil, false, err
	}
	buffer.To, err = parseTime(to)
	if err != nil {
		return nil, false, err
	}
	if !buffer.valid() {
		return nil, false, fail(400, "invalid_buffer", "bufferFrom must precede bufferTo")
	}
	return buffer, true, nil
}

func (s *Server) findInstallations(w http.ResponseWriter, r *http.Request, _ principal) error {
	userID := r.URL.Query().Get("userId")
	if !containsText(userID, 256) {
		return fail(400, "invalid_user", "userId is required")
	}
	return installationPage(w, r, s.store.read(), userID, s.now())
}

func installationPage(w http.ResponseWriter, r *http.Request, q querySet, userID string, now time.Time) error {
	return scanPage(r.Context(), w, r, q, "SELECT "+installationColumns+
		" WHERE COALESCE(i.project_id,'')=? AND i.user_id = ? ORDER BY i.last_contact DESC, i.id", []any{r.PathValue("projectId"), userID}, func(row scanner) (installation, error) {
		i, err := scanInstallation(row)
		i.Policy.Mode = i.Policy.effective(now)
		return i, err
	})
}

func (s *Server) installationView(w http.ResponseWriter, r *http.Request, _ principal) error {
	i, err := loadInstallation(r.Context(), s.store.read(), r.PathValue("id"))
	if err != nil {
		return err
	}
	i.Policy.Mode = i.Policy.effective(s.now())
	return writeJSON(w, 200, i)
}

func (s *Server) setPolicy(w http.ResponseWriter, r *http.Request, p principal) error {
	var input struct {
		Mode             string     `json:"mode"`
		ExpiresAt        *time.Time `json:"expiresAt"`
		Level            *string    `json:"level"`
		BufferBytes      *int64     `json:"bufferBytes"`
		RetentionSeconds *int64     `json:"retentionSeconds"`
	}
	if err := readJSON(w, r, 32*1024, &input); err != nil {
		return err
	}
	if !slices.Contains([]string{localOnly, active, stopped}, input.Mode) ||
		(input.Mode == active && input.ExpiresAt == nil) || (input.Mode == stopped && input.ExpiresAt != nil) ||
		(input.Level != nil && !slices.Contains(levels, *input.Level)) ||
		(input.BufferBytes != nil && (*input.BufferBytes < 1 || *input.BufferBytes > 1024*1024*1024)) ||
		(input.RetentionSeconds != nil && (*input.RetentionSeconds < 1 || *input.RetentionSeconds > 90*86400)) {
		return fail(422, "invalid_policy", "invalid mode, expiration, or collection settings")
	}
	ctx, installationID := r.Context(), r.PathValue("id")
	userID, err := installationUser(ctx, s.store.read(), installationID)
	if err != nil {
		return err
	}
	var updated policy
	err = s.store.write(ctx, userLock(scopedUser(r.PathValue("projectId"), userID)), func(q querySet) error {
		i, err := loadInstallation(ctx, q, installationID)
		if err != nil {
			return err
		}
		now := s.now()
		updated = i.Policy
		updated.Mode, updated.Revision, updated.ExpiresAt = input.Mode, updated.Revision+1, nil
		if input.ExpiresAt != nil {
			if !validTime(*input.ExpiresAt) || !input.ExpiresAt.After(now) {
				return fail(422, "invalid_policy", "policy expiration must be in the future")
			}
			value := input.ExpiresAt.UTC()
			updated.ExpiresAt = &value
		}
		if input.Level != nil {
			updated.Level = *input.Level
		}
		if input.BufferBytes != nil {
			updated.BufferBytes = *input.BufferBytes
		}
		if input.RetentionSeconds != nil {
			updated.RetentionSeconds = *input.RetentionSeconds
		}
		if err := suppressTracking(ctx, q, i, now); err != nil {
			return err
		}
		return applyPolicy(ctx, q, installationID, p.Subject, updated, now)
	})
	if err != nil {
		return err
	}
	s.events.publishDevice(scopedUser(r.PathValue("projectId"), userID), installationID)
	return writeJSON(w, 200, updated)
}

func applyPolicy(ctx context.Context, q querySet, installationID, actor string, updated policy, now time.Time) error {
	var expiresAt any
	if updated.ExpiresAt != nil {
		expiresAt = updated.ExpiresAt.UnixNano()
	}
	stamp := now.UnixNano()
	if _, err := q.exec(ctx, `UPDATE installations SET mode = ?, revision = ?, policy_expires = ?,
		level = ?, buffer_bytes = ?, retention_seconds = ? WHERE id = ?`,
		updated.Mode, updated.Revision, expiresAt, updated.Level, updated.BufferBytes, updated.RetentionSeconds, installationID); err != nil {
		return err
	}
	var err error
	if updated.Mode != active {
		_, err = q.exec(ctx, `UPDATE commands SET status = ?, updated_at = ?
			WHERE installation_id = ? AND status IN (?, ?) AND expires_at > ?`,
			cancelled, stamp, installationID, waiting, uploading, stamp)
	} else if expiresAt != nil {
		_, err = q.exec(ctx, `UPDATE commands SET expires_at = ?, updated_at = ?
			WHERE installation_id = ? AND status IN (?, ?) AND expires_at > ?`,
			expiresAt, stamp, installationID, waiting, uploading, expiresAt)
	}
	if err != nil {
		return err
	}
	if err := savePolicy(ctx, q, installationID, updated); err != nil {
		return err
	}
	return logAction(ctx, q, installationID, actor, "policy."+updated.Mode, now, updated)
}

func userLock(userID string) string {
	return "user:" + userID
}

func installationUser(ctx context.Context, q querySet, installationID string) (string, error) {
	var userID string
	err := q.row(ctx, "SELECT user_id FROM installations WHERE id = ?", installationID).Scan(&userID)
	return userID, notFound(err, "installation")
}

func savePolicy(ctx context.Context, q querySet, installationID string, p policy) error {
	_, err := q.exec(ctx, "INSERT INTO policies (installation_id, revision, content) VALUES (?, ?, ?)",
		installationID, p.Revision, encode(p))
	return err
}

func logAction(ctx context.Context, q querySet, installationID, actor, action string, now time.Time, details any) error {
	_, err := q.exec(ctx, `INSERT INTO audit (id, installation_id, actor, action, occurred_at, details)
		VALUES (?, ?, ?, ?, ?, ?)`, id(), installationID, actor, action, now.UnixNano(), encode(details))
	return err
}

func ensureInstallation(ctx context.Context, q querySet, installationID string) error {
	var found string
	return notFound(q.row(ctx, "SELECT id FROM installations WHERE id = ?", installationID).Scan(&found), "installation")
}

func absent(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
