package diagnostics

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

const commandColumns = `c.id, c.installation_id, c.from_at, c.to_at, c.expires_at, c.types, c.status,
	c.created_at, c.updated_at, c.result, c.source, (SELECT COUNT(*) FROM command_records cr WHERE cr.command_id = c.id)
	FROM commands c`

func scanCommand(row scanner, now time.Time) (command, error) {
	var c command
	var from, to, expires, created, updated int64
	var types string
	var result sql.NullString
	err := row.Scan(&c.ID, &c.InstallationID, &from, &to, &expires, &types, &c.Status, &created, &updated, &result, &c.Source, &c.AcceptedCount)
	if err != nil {
		return c, err
	}
	c.Range, c.ExpiresAt = interval{instant(from), instant(to)}, instant(expires)
	c.CreatedAt, c.UpdatedAt = instant(created), instant(updated)
	if (c.Status == waiting || c.Status == uploading) && !now.Before(c.ExpiresAt) {
		c.Status = expired
		c.UpdatedAt = c.ExpiresAt
	}
	if err := json.Unmarshal([]byte(types), &c.Types); err != nil {
		return c, err
	}
	if result.Valid {
		err = json.Unmarshal([]byte(result.String), &c.Result)
	}
	return c, err
}

func loadCommand(ctx context.Context, q querySet, commandID string, now time.Time) (command, error) {
	c, err := scanCommand(q.row(ctx, "SELECT "+commandColumns+" WHERE c.id = ?", commandID), now)
	return c, notFound(err, "command")
}

func installationCommand(ctx context.Context, q querySet, installationID, commandID string, now time.Time) (command, error) {
	c, err := loadCommand(ctx, q, commandID, now)
	if err == nil && c.InstallationID != installationID {
		err = fail(404, "not_found", "command was not found")
	}
	return c, err
}

func canUpload(i installation, c command, now time.Time) error {
	if i.Policy.effective(now) != active {
		return fail(403, "collection_disabled", "collection is disabled for this installation")
	}
	if !now.Before(c.ExpiresAt) || (c.Status != waiting && c.Status != uploading) {
		return fail(410, "command_closed", "the upload command is closed")
	}
	return nil
}

func (s *Server) createCommand(w http.ResponseWriter, r *http.Request, p principal) error {
	var input struct {
		interval
		ExpiresAt time.Time `json:"expiresAt"`
		Types     []string  `json:"types"`
	}
	if err := readJSON(w, r, 32*1024, &input); err != nil {
		return err
	}
	if !input.interval.valid() || !validTime(input.ExpiresAt) || !validTypes(input.Types) {
		return fail(422, "invalid_command", "valid from, to, expiresAt and record types are required")
	}
	normalizeInterval(&input.interval)
	ctx, installationID := r.Context(), r.PathValue("id")
	userID, err := installationUser(ctx, s.store.read(), installationID)
	if err != nil {
		return err
	}
	var value command
	err = s.store.write(ctx, userLock(scopedUser(r.PathValue("projectId"), userID)), func(q querySet) error {
		i, err := loadInstallation(ctx, q, installationID)
		if err != nil {
			return err
		}
		now := s.now()
		if i.Policy.effective(now) != active {
			return fail(403, "collection_disabled", "enable collection before requesting an upload")
		}
		if !input.ExpiresAt.After(now) {
			return fail(422, "invalid_command", "command expiration must be in the future")
		}
		value = command{
			ID: id(), InstallationID: installationID, Range: input.interval, Types: input.Types,
			ExpiresAt: input.ExpiresAt.UTC(), Status: waiting, Source: "manual", CreatedAt: now, UpdatedAt: now,
		}
		if i.Policy.ExpiresAt != nil && value.ExpiresAt.After(*i.Policy.ExpiresAt) {
			value.ExpiresAt = *i.Policy.ExpiresAt
		}
		var pending int
		if err := q.row(ctx, `SELECT COUNT(*) FROM commands WHERE installation_id = ?
			AND status IN (?, ?) AND expires_at > ?`, installationID, waiting, uploading, now.UnixNano()).Scan(&pending); err != nil {
			return err
		}
		if pending >= 50 {
			return fail(409, "queue_full", "the installation has 50 open commands")
		}
		return insertCommand(ctx, q, value, p.Subject)
	})
	if err != nil {
		return err
	}
	s.events.publishDevice(scopedUser(r.PathValue("projectId"), userID), installationID)
	return writeJSON(w, http.StatusCreated, value)
}

func insertCommand(ctx context.Context, q querySet, c command, actor string) error {
	if _, err := q.exec(ctx, `INSERT INTO commands
		(id, installation_id, from_at, to_at, expires_at, types, status, created_at, updated_at, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.InstallationID, c.Range.From.UnixNano(),
		c.Range.To.UnixNano(), c.ExpiresAt.UnixNano(), encode(c.Types), c.Status, c.CreatedAt.UnixNano(), c.UpdatedAt.UnixNano(), c.Source); err != nil {
		return err
	}
	return logAction(ctx, q, c.InstallationID, actor, "command.create", c.CreatedAt, c)
}

type commandDetail struct {
	command
	ReportedBuffer *interval  `json:"reportedBuffer"`
	AvailableRange *interval  `json:"availableRange"`
	ReportedAt     *time.Time `json:"reportedAt"`
}

func (s *Server) getCommand(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	c, err := loadCommand(ctx, q, r.PathValue("commandId"), s.now())
	if err != nil {
		return err
	}
	i, err := loadInstallation(ctx, q, c.InstallationID)
	if err != nil {
		return err
	}
	detail := commandDetail{command: c, ReportedBuffer: i.Buffer, ReportedAt: i.BufferReportedAt}
	if c.Result != nil {
		detail.AvailableRange = c.Result.Range
	} else if i.Buffer != nil {
		value := c.Range
		if i.Buffer.From.After(value.From) {
			value.From = i.Buffer.From
		}
		if i.Buffer.To.Before(value.To) {
			value.To = i.Buffer.To
		}
		if value.valid() {
			detail.AvailableRange = &value
		}
	}
	return writeJSON(w, 200, detail)
}

func (s *Server) listCommands(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q, now := r.Context(), s.store.read(), s.now()
	installationID := r.PathValue("id")
	if err := ensureInstallation(ctx, q, installationID); err != nil {
		return err
	}
	return scanPage(ctx, w, r, q, "SELECT "+commandColumns+" WHERE c.installation_id = ? ORDER BY c.created_at DESC, c.id",
		[]any{installationID}, func(row scanner) (command, error) { return scanCommand(row, now) })
}

func (s *Server) finishCommand(w http.ResponseWriter, r *http.Request, p principal) error {
	var input commandResult
	if err := readJSON(w, r, 64*1024, &input); err != nil {
		return err
	}
	if !slices.Contains([]string{"complete", "partial", "no_data"}, input.Status) || input.Count < 0 ||
		!validIndexText(input.Reason, 4096) ||
		(input.Status == "no_data" && (input.Range != nil || input.Count != 0)) ||
		(input.Status != "no_data" && (input.Range == nil || !input.Range.valid() || input.Count == 0)) {
		return fail(422, "invalid_result", "invalid result status, count or range")
	}
	if input.Range != nil {
		normalizeInterval(input.Range)
	}
	ctx, installationID, commandID := r.Context(), r.PathValue("id"), r.PathValue("commandId")
	var c command
	var changed bool
	err := s.store.write(ctx, userLock(scopedUser(p.ProjectID, p.Subject)), func(q querySet) error {
		i, err := appInstallation(ctx, q, installationID, p)
		if err != nil {
			return err
		}
		now := s.now()
		c, err = installationCommand(ctx, q, installationID, commandID, now)
		if err != nil {
			return err
		}
		if c.Result != nil && encode(c.Result) == encode(input) {
			return nil
		}
		if err := canUpload(i, c, now); err != nil {
			return err
		}
		if c.AcceptedCount != input.Count || (input.Range != nil && !input.Range.within(c.Range)) {
			return fail(409, "result_mismatch", "result does not match the confirmed records or requested range")
		}
		if input.Range != nil {
			var first, last int64
			err := q.row(ctx, `SELECT MIN(r.device_at), MAX(r.device_at) FROM command_records cr JOIN records r
				ON r.installation_id = cr.installation_id AND r.id = cr.record_id WHERE cr.command_id = ?`, commandID).Scan(&first, &last)
			if err != nil {
				return err
			}
			if !input.Range.includes(instant(first)) || !input.Range.includes(instant(last)) {
				return fail(409, "result_mismatch", "result range excludes confirmed records")
			}
		}
		now = s.now()
		if err := canUpload(i, c, now); err != nil {
			return err
		}
		c.Status, c.Result, c.UpdatedAt = input.Status, &input, now
		if _, err := q.exec(ctx, "UPDATE commands SET status = ?, updated_at = ?, result = ? WHERE id = ?",
			c.Status, now.UnixNano(), encode(c.Result), c.ID); err != nil {
			return err
		}
		_, err = q.exec(ctx, "UPDATE installations SET last_contact = ? WHERE id = ?", now.UnixNano(), installationID)
		changed = err == nil
		return err
	})
	if err != nil {
		return err
	}
	if changed {
		s.notifyTrackingList(ctx, p.ProjectID, p.Subject)
		s.events.publishDevice(scopedUser(p.ProjectID, p.Subject), installationID)
	}
	return writeJSON(w, 200, c)
}
