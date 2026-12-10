package diagnostics

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

const (
	trackingDuration = 24 * time.Hour
	trackingLookback = 24 * time.Hour
	trackingInterval = 5 * time.Minute
)

type trackingView struct {
	ID                string     `json:"trackingId"`
	UserID            string     `json:"userId"`
	StartedAt         time.Time  `json:"startedAt"`
	ExpiresAt         time.Time  `json:"expiresAt"`
	StoppedAt         *time.Time `json:"stoppedAt"`
	Status            string     `json:"status"`
	Actor             string     `json:"actor"`
	InstallationCount int64      `json:"installationCount"`
	RecordCount       int64      `json:"recordCount"`
	LastContact       *time.Time `json:"lastContact"`
	generation        int64
}

const trackingFields = `t.id, t.user_id, t.generation, t.started_at, t.expires_at, t.stopped_at, t.actor`

const trackingSummary = `(SELECT COUNT(*) FROM installations i WHERE i.user_id = t.user_id),
	(SELECT COUNT(*) FROM installations i JOIN records r ON r.installation_id = i.id WHERE i.user_id = t.user_id),
	(SELECT MAX(i.last_contact) FROM installations i WHERE i.user_id = t.user_id)`

func scanTracking(row scanner, now time.Time, summary bool) (trackingView, error) {
	var t trackingView
	var started, expires int64
	var stoppedAt, lastContact sql.NullInt64
	values := []any{&t.ID, &t.UserID, &t.generation, &started, &expires, &stoppedAt, &t.Actor}
	if summary {
		values = append(values, &t.InstallationCount, &t.RecordCount, &lastContact)
	}
	err := row.Scan(values...)
	t.StartedAt, t.ExpiresAt, t.StoppedAt = instant(started), instant(expires), nullableInstant(stoppedAt)
	t.LastContact = nullableInstant(lastContact)
	switch {
	case t.StoppedAt != nil:
		t.Status = "stopped"
	case !t.ExpiresAt.After(now):
		t.Status = "expired"
	default:
		t.Status = "tracking"
	}
	return t, err
}

func trackingByUser(ctx context.Context, q querySet, userID string, now time.Time) (trackingView, error) {
	return scanTracking(q.row(ctx, "SELECT "+trackingFields+" FROM tracked_users t WHERE t.user_id = ?", userID), now, false)
}

func trackingByID(ctx context.Context, q querySet, id string, now time.Time) (trackingView, error) {
	t, err := scanTracking(q.row(ctx, "SELECT "+trackingFields+", "+trackingSummary+" FROM tracked_users t WHERE t.id = ?", id), now, true)
	return t, notFound(err, "tracked user")
}

func trackingUser(ctx context.Context, q querySet, id string) (string, error) {
	var userID string
	err := q.row(ctx, "SELECT user_id FROM tracked_users WHERE id = ?", id).Scan(&userID)
	return userID, notFound(err, "tracked user")
}

func (s *Server) startTracking(w http.ResponseWriter, r *http.Request, p principal) error {
	var input struct {
		UserID string `json:"userId"`
	}
	if err := readJSON(w, r, 16*1024, &input); err != nil {
		return err
	}
	if !containsText(input.UserID, 256) {
		return fail(422, "invalid_user", "a valid userId is required")
	}
	ctx := r.Context()
	status := http.StatusOK
	var result trackingView
	err := s.store.write(ctx, userLock(input.UserID), func(q querySet) error {
		now := s.now()
		t, err := trackingByUser(ctx, q, input.UserID, now)
		switch {
		case absent(err):
			t.ID = id()
			status = http.StatusCreated
			_, err = q.exec(ctx, `INSERT INTO tracked_users (id, user_id, generation, started_at, expires_at, actor)
				VALUES (?, ?, 1, ?, ?, ?)`, t.ID, input.UserID, now.UnixNano(), now.Add(trackingDuration).UnixNano(), p.Subject)
		case err == nil && t.Status != "tracking":
			_, err = q.exec(ctx, `UPDATE tracked_users SET generation = generation + 1, started_at = ?, expires_at = ?,
				stopped_at = NULL, actor = ?, stopped_by = NULL WHERE id = ?`, now.UnixNano(), now.Add(trackingDuration).UnixNano(), p.Subject, t.ID)
		}
		if err != nil {
			return err
		}
		result, err = trackingByID(ctx, q, t.ID, now)
		return err
	})
	if err != nil {
		return err
	}
	return writeJSON(w, status, result)
}

func (s *Server) listTracking(w http.ResponseWriter, r *http.Request, _ principal) error {
	now := s.now()
	return scanPage(r.Context(), w, r, s.store.read(), "SELECT "+trackingFields+", "+trackingSummary+
		" FROM tracked_users t ORDER BY t.started_at DESC, t.id", nil,
		func(row scanner) (trackingView, error) { return scanTracking(row, now, true) })
}

func (s *Server) getTracking(w http.ResponseWriter, r *http.Request, _ principal) error {
	t, err := trackingByID(r.Context(), s.store.read(), r.PathValue("trackingId"), s.now())
	if err != nil {
		return err
	}
	return writeJSON(w, 200, t)
}

func (s *Server) trackedInstallations(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q, now := r.Context(), s.store.read(), s.now()
	userID, err := trackingUser(ctx, q, r.PathValue("trackingId"))
	if err != nil {
		return err
	}
	return installationPage(w, r, q, userID, now)
}

func (s *Server) trackedRecords(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	userID, err := trackingUser(ctx, q, r.PathValue("trackingId"))
	if err != nil {
		return err
	}
	return scanPage(ctx, w, r, q, `SELECT r.content, r.received_at, r.retrace_status, r.restored_stack, r.retrace_error
		FROM records r JOIN installations i ON i.id = r.installation_id WHERE i.user_id = ?
		AND r.kind IN ('log', 'exception') ORDER BY r.received_at DESC, r.installation_id, r.seq DESC`, []any{userID}, scanRecord)
}

type trackingInstallation struct {
	commandID  sql.NullString
	lastIssued sql.NullInt64
	suppressed bool
}

func syncTracking(ctx context.Context, q querySet, i *installation, now time.Time) error {
	t, err := trackingByUser(ctx, q, i.UserID, now)
	if absent(err) || (err == nil && t.Status != "tracking") {
		return nil
	}
	if err != nil {
		return err
	}
	var link trackingInstallation
	err = q.row(ctx, `SELECT command_id, last_issued_at, suppressed FROM tracking_installations
		WHERE tracking_id = ? AND installation_id = ? AND generation = ?`, t.ID, i.ID, t.generation).
		Scan(&link.commandID, &link.lastIssued, &link.suppressed)
	if absent(err) {
		_, err = q.exec(ctx, `INSERT INTO tracking_installations (tracking_id, installation_id, generation)
			VALUES (?, ?, ?) ON CONFLICT (tracking_id, installation_id) DO UPDATE SET generation = excluded.generation,
			managed_revision = NULL, command_id = NULL, last_issued_at = NULL, suppressed = FALSE`, t.ID, i.ID, t.generation)
	}
	if err != nil || link.suppressed {
		return err
	}

	if i.Policy.effective(now) != active {
		i.Policy.Mode, i.Policy.Revision, i.Policy.ExpiresAt = active, i.Policy.Revision+1, &t.ExpiresAt
		if err := applyPolicy(ctx, q, i.ID, t.Actor, i.Policy, now); err != nil {
			return err
		}
		if _, err := q.exec(ctx, `UPDATE tracking_installations SET managed_revision = ?
			WHERE tracking_id = ? AND installation_id = ?`, i.Policy.Revision, t.ID, i.ID); err != nil {
			return err
		}
	}

	if link.commandID.Valid {
		c, err := loadCommand(ctx, q, link.commandID.String, now)
		if err != nil {
			return err
		}
		if c.Status == waiting || c.Status == uploading {
			return nil
		}
		if link.lastIssued.Valid && now.Sub(instant(link.lastIssued.Int64)) < trackingInterval {
			return nil
		}
	}
	deadline := *i.Policy.ExpiresAt
	if t.ExpiresAt.Before(deadline) {
		deadline = t.ExpiresAt
	}
	c := command{
		ID: id(), InstallationID: i.ID, Range: interval{t.StartedAt.Add(-trackingLookback), now},
		ExpiresAt: deadline, Types: kinds, Status: waiting, Source: "tracking", CreatedAt: now, UpdatedAt: now,
	}
	if err := insertCommand(ctx, q, c, t.Actor); err != nil {
		return err
	}
	_, err = q.exec(ctx, `UPDATE tracking_installations SET command_id = ?, last_issued_at = ?
		WHERE tracking_id = ? AND installation_id = ?`, c.ID, now.UnixNano(), t.ID, i.ID)
	return err
}

func suppressTracking(ctx context.Context, q querySet, i installation, now time.Time) error {
	t, err := trackingByUser(ctx, q, i.UserID, now)
	if absent(err) || (err == nil && t.Status != "tracking") {
		return nil
	}
	if err != nil {
		return err
	}
	if err := cancelTrackedCommand(ctx, q, t, i.ID, now); err != nil {
		return err
	}
	_, err = q.exec(ctx, `INSERT INTO tracking_installations (tracking_id, installation_id, generation, suppressed)
		VALUES (?, ?, ?, TRUE) ON CONFLICT (tracking_id, installation_id) DO UPDATE SET generation = excluded.generation,
		suppressed = TRUE, managed_revision = NULL, command_id = NULL, last_issued_at = NULL`, t.ID, i.ID, t.generation)
	return err
}

func cancelTrackedCommand(ctx context.Context, q querySet, t trackingView, installationID string, now time.Time) error {
	_, err := q.exec(ctx, `UPDATE commands SET status = ?, updated_at = ?
		WHERE status IN (?, ?) AND expires_at > ? AND id = (SELECT command_id FROM tracking_installations
			WHERE tracking_id = ? AND installation_id = ? AND generation = ?)`, cancelled, now.UnixNano(), waiting,
		uploading, now.UnixNano(), t.ID, installationID, t.generation)
	return err
}

func (s *Server) stopTracking(w http.ResponseWriter, r *http.Request, p principal) error {
	ctx, trackingID := r.Context(), r.PathValue("trackingId")
	userID, err := trackingUser(ctx, s.store.read(), trackingID)
	if err != nil {
		return err
	}
	err = s.store.write(ctx, userLock(userID), func(q querySet) error {
		now := s.now()
		current, err := trackingByUser(ctx, q, userID, now)
		if err != nil || current.Status != "tracking" {
			return err
		}
		if _, err := q.exec(ctx, "UPDATE tracked_users SET stopped_at = ?, stopped_by = ? WHERE id = ?",
			now.UnixNano(), p.Subject, trackingID); err != nil {
			return err
		}
		links, err := trackedLinks(ctx, q, current)
		if err != nil {
			return err
		}
		for installationID, managedRevision := range links {
			if err := cancelTrackedCommand(ctx, q, current, installationID, now); err != nil {
				return err
			}
			if err := logAction(ctx, q, installationID, p.Subject, "tracking.stop", now, map[string]string{"trackingId": trackingID}); err != nil {
				return err
			}
			if !managedRevision.Valid {
				continue
			}
			i, err := loadInstallation(ctx, q, installationID)
			if err != nil {
				return err
			}
			if i.Policy.Revision == managedRevision.Int64 {
				i.Policy.Mode, i.Policy.Revision, i.Policy.ExpiresAt = stopped, i.Policy.Revision+1, nil
				if err := applyPolicy(ctx, q, installationID, p.Subject, i.Policy, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	t, err := trackingByID(ctx, s.store.read(), trackingID, s.now())
	if err != nil {
		return err
	}
	return writeJSON(w, 200, t)
}

func trackedLinks(ctx context.Context, q querySet, t trackingView) (map[string]sql.NullInt64, error) {
	rows, err := q.rows(ctx, `SELECT installation_id, managed_revision FROM tracking_installations
		WHERE tracking_id = ? AND generation = ? AND suppressed = FALSE`, t.ID, t.generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]sql.NullInt64{}
	for rows.Next() {
		var installationID string
		var revision sql.NullInt64
		if err := rows.Scan(&installationID, &revision); err != nil {
			return nil, err
		}
		result[installationID] = revision
	}
	return result, rows.Err()
}
