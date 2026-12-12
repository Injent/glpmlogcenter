package diagnostics

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

const (
	trackingCommandLifetime = 24 * time.Hour
	trackingLookback        = 24 * time.Hour
	defaultUploadSeconds    = 60
)

type uploadSettings struct {
	UploadFrom      time.Time `json:"uploadFrom"`
	IntervalSeconds int64     `json:"intervalSeconds"`
}

type trackingView struct {
	uploadSettings
	ID                string     `json:"trackingId"`
	UserID            string     `json:"userId"`
	StartedAt         time.Time  `json:"startedAt"`
	ExpiresAt         *time.Time `json:"expiresAt"`
	StoppedAt         *time.Time `json:"stoppedAt"`
	Status            string     `json:"status"`
	Actor             string     `json:"actor"`
	InstallationCount int64      `json:"installationCount"`
	RecordCount       int64      `json:"recordCount"`
	LastContact       *time.Time `json:"lastContact"`
	generation        int64
}

const trackingFields = `t.id, t.user_id, t.generation, t.started_at, t.expires_at, t.stopped_at, t.actor,
    (SELECT upload_from FROM tracking_upload_settings WHERE tracking_id=t.id),
    (SELECT interval_seconds FROM tracking_upload_settings WHERE tracking_id=t.id)`

const trackingSummary = `(SELECT COUNT(*) FROM installations i WHERE i.user_id = t.user_id AND COALESCE(i.project_id,'') = COALESCE(t.project_id,'')),
	(SELECT COUNT(*) FROM installations i JOIN records r ON r.installation_id = i.id WHERE i.user_id = t.user_id AND COALESCE(i.project_id,'') = COALESCE(t.project_id,'')),
	(SELECT MAX(i.last_contact) FROM installations i WHERE i.user_id = t.user_id AND COALESCE(i.project_id,'') = COALESCE(t.project_id,''))`

func scanTracking(row scanner, now time.Time, summary bool) (trackingView, error) {
	var t trackingView
	var started, expires int64
	var stoppedAt, lastContact, from, seconds sql.NullInt64
	values := []any{&t.ID, &t.UserID, &t.generation, &started, &expires, &stoppedAt, &t.Actor, &from, &seconds}
	if summary {
		values = append(values, &t.InstallationCount, &t.RecordCount, &lastContact)
	}
	if err := row.Scan(values...); err != nil {
		return trackingView{}, err
	}
	t.StartedAt, t.StoppedAt = instant(started), nullableInstant(stoppedAt)
	t.UploadFrom, t.IntervalSeconds = t.StartedAt.Add(-trackingLookback), defaultUploadSeconds
	if from.Valid {
		t.UploadFrom, t.IntervalSeconds = instant(from.Int64), seconds.Int64
	}
	// A zero deadline keeps the existing storage schema compatible.
	t.ExpiresAt = nullableInstant(sql.NullInt64{Int64: expires, Valid: expires != 0})
	t.LastContact = nullableInstant(lastContact)
	switch {
	case t.StoppedAt != nil:
		t.Status = "stopped"
	case t.ExpiresAt != nil && !t.ExpiresAt.After(now):
		t.Status = "expired"
	default:
		t.Status = "tracking"
	}
	return t, nil
}

func trackingByUser(ctx context.Context, q querySet, projectID, userID string, now time.Time) (trackingView, error) {
	return scanTracking(q.row(ctx, "SELECT "+trackingFields+" FROM tracked_users t WHERE COALESCE(t.project_id,'')=? AND t.user_id = ?", projectID, userID), now, false)
}

func trackingByID(ctx context.Context, q querySet, projectID, id string, now time.Time) (trackingView, error) {
	t, err := scanTracking(q.row(ctx, "SELECT "+trackingFields+", "+trackingSummary+" FROM tracked_users t WHERE COALESCE(t.project_id,'')=? AND t.id = ?", projectID, id), now, true)
	return t, notFound(err, "tracked user")
}

func trackingUser(ctx context.Context, q querySet, projectID, id string) (string, error) {
	var userID string
	err := q.row(ctx, "SELECT user_id FROM tracked_users WHERE COALESCE(project_id,'')=? AND id = ?", projectID, id).Scan(&userID)
	return userID, notFound(err, "tracked user")
}

func (s *Server) notifyTrackingList(ctx context.Context, projectID, userID string) {
	if !s.events.hasSubscribers(trackingListTopic(projectID)) {
		return
	}
	var tracked bool
	err := s.store.read().row(ctx, "SELECT EXISTS (SELECT 1 FROM tracked_users WHERE COALESCE(project_id,'')=? AND user_id = ?)", projectID, userID).Scan(&tracked)
	if err == nil && tracked {
		s.events.publish(trackingListTopic(projectID))
	}
}

func (s *Server) startTracking(w http.ResponseWriter, r *http.Request, p principal) error {
	projectID := r.PathValue("projectId")
	var input struct {
		UserID   string          `json:"userId"`
		Settings *uploadSettings `json:"policy"`
	}
	if err := readJSON(w, r, 16*1024, &input); err != nil {
		return err
	}
	if !containsText(input.UserID, 256) {
		return fail(422, "invalid_user", "a valid userId is required")
	}
	if input.Settings != nil {
		if err := input.Settings.validate(); err != nil {
			return err
		}
	}
	ctx := r.Context()
	status := http.StatusOK
	var result trackingView
	err := s.store.write(ctx, userLock(scopedUser(projectID, input.UserID)), func(q querySet) error {
		now := s.now()
		t, err := trackingByUser(ctx, q, projectID, input.UserID, now)
		switch {
		case absent(err):
			t.ID = id()
			status = http.StatusCreated
			_, err = q.exec(ctx, `INSERT INTO tracked_users (id, project_id, user_id, generation, started_at, expires_at, actor)
				VALUES (?, NULLIF(?,''), ?, 1, ?, 0, ?)`, t.ID, projectID, input.UserID, now.UnixNano(), p.Subject)
		case err == nil && t.Status != "tracking":
			_, err = q.exec(ctx, `UPDATE tracked_users SET generation = generation + 1, started_at = ?, expires_at = 0,
				stopped_at = NULL, actor = ?, stopped_by = NULL WHERE id = ?`, now.UnixNano(), p.Subject, t.ID)
		}
		if err != nil {
			return err
		}
		if input.Settings != nil && t.Status != "tracking" {
			if err = input.Settings.save(ctx, q, t.ID); err != nil {
				return err
			}
		}
		result, err = trackingByID(ctx, q, projectID, t.ID, now)
		return err
	})
	if err != nil {
		return err
	}
	s.events.publish(trackingListTopic(projectID))
	s.events.publishDevice(scopedUser(projectID, input.UserID))
	return writeJSON(w, status, result)
}

func (s *Server) listTracking(w http.ResponseWriter, r *http.Request, _ principal) error {
	now := s.now()
	return scanPage(r.Context(), w, r, s.store.read(), "SELECT "+trackingFields+", "+trackingSummary+
		" FROM tracked_users t WHERE COALESCE(t.project_id,'')=? ORDER BY t.started_at DESC, t.id", []any{r.PathValue("projectId")},
		func(row scanner) (trackingView, error) { return scanTracking(row, now, true) })
}

func (s *Server) getTracking(w http.ResponseWriter, r *http.Request, _ principal) error {
	t, err := trackingByID(r.Context(), s.store.read(), r.PathValue("projectId"), r.PathValue("trackingId"), s.now())
	if err != nil {
		return err
	}
	return writeJSON(w, 200, t)
}

func (s *Server) trackedInstallations(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q, now := r.Context(), s.store.read(), s.now()
	userID, err := trackingUser(ctx, q, r.PathValue("projectId"), r.PathValue("trackingId"))
	if err != nil {
		return err
	}
	return installationPage(w, r, q, userID, now)
}

func (s *Server) trackedRecords(w http.ResponseWriter, r *http.Request, _ principal) error {
	projectID := r.PathValue("projectId")
	ctx, q := r.Context(), s.store.read()
	userID, err := trackingUser(ctx, q, projectID, r.PathValue("trackingId"))
	if err != nil {
		return err
	}
	return scanPage(ctx, w, r, q, `SELECT r.content, r.received_at, r.retrace_status, r.restored_stack, r.retrace_error
		FROM records r JOIN installations i ON i.id = r.installation_id WHERE COALESCE(i.project_id,'')=? AND i.user_id = ?
		AND r.kind IN ('log', 'exception') ORDER BY r.received_at DESC, r.installation_id, r.seq DESC`, []any{projectID, userID}, scanRecord)
}

type trackingInstallation struct {
	commandID sql.NullString

	managedRevision sql.NullInt64
	suppressed      bool
}

func syncTracking(ctx context.Context, q querySet, i *installation, now time.Time) error {
	t, err := trackingByUser(ctx, q, i.ProjectID, i.UserID, now)
	if absent(err) || (err == nil && t.Status != "tracking") {
		return nil
	}
	if err != nil {
		return err
	}
	var link trackingInstallation
	err = q.row(ctx, `SELECT command_id, managed_revision, suppressed FROM tracking_installations
		WHERE tracking_id = ? AND installation_id = ? AND generation = ?`, t.ID, i.ID, t.generation).
		Scan(&link.commandID, &link.managedRevision, &link.suppressed)
	if absent(err) {
		_, err = q.exec(ctx, `INSERT INTO tracking_installations (tracking_id, installation_id, generation)
			VALUES (?, ?, ?) ON CONFLICT (tracking_id, installation_id) DO UPDATE SET generation = excluded.generation,
			managed_revision = NULL, command_id = NULL, last_issued_at = NULL, suppressed = FALSE`, t.ID, i.ID, t.generation)
	}
	if err != nil || link.suppressed {
		return err
	}

	managedDeadline := i.Policy.ExpiresAt != nil && link.managedRevision.Valid && link.managedRevision.Int64 == i.Policy.Revision
	if i.Policy.effective(now) != active || managedDeadline {
		i.Policy.Mode, i.Policy.Revision, i.Policy.ExpiresAt = active, i.Policy.Revision+1, nil
		if err := applyPolicy(ctx, q, i.ID, t.Actor, i.Policy, now); err != nil {
			return err
		}
		if _, err := q.exec(ctx, `UPDATE tracking_installations SET managed_revision = ?
			WHERE tracking_id = ? AND installation_id = ?`, i.Policy.Revision, t.ID, i.ID); err != nil {
			return err
		}
	}

	// Project clients keep the ACTIVE revision. Legacy clients receive one snapshot per run.
	if i.ProjectID != "" || link.commandID.Valid {
		return nil
	}
	from, to := t.UploadFrom, now
	if !from.Before(to) {
		return nil
	}
	deadline := now.Add(trackingCommandLifetime)
	if i.Policy.ExpiresAt != nil && i.Policy.ExpiresAt.Before(deadline) {
		deadline = *i.Policy.ExpiresAt
	}
	c := command{
		ID: id(), InstallationID: i.ID, Range: interval{from, to},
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
	t, err := trackingByUser(ctx, q, i.ProjectID, i.UserID, now)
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
	projectID := r.PathValue("projectId")
	ctx, trackingID := r.Context(), r.PathValue("trackingId")
	userID, err := trackingUser(ctx, s.store.read(), projectID, trackingID)
	if err != nil {
		return err
	}
	var affected []string
	err = s.store.write(ctx, userLock(scopedUser(projectID, userID)), func(q querySet) error {
		now := s.now()
		current, err := trackingByUser(ctx, q, projectID, userID, now)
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
			affected = append(affected, installationID)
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
	s.events.publish(trackingListTopic(projectID))
	s.events.publishDevice(scopedUser(projectID, userID), affected...)
	t, err := trackingByID(ctx, s.store.read(), projectID, trackingID, s.now())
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

func devicePolicy(ctx context.Context, q querySet, i installation, now time.Time) (controlResponse, error) {
	result := controlResponse{policy: i.Policy, Commands: []command{}, PollAfterSeconds: 60, ServerTime: now}
	result.Mode = i.Policy.effective(now)
	if result.Mode == active {
		t, err := trackingByUser(ctx, q, i.ProjectID, i.UserID, now)
		if err != nil && !absent(err) {
			return result, err
		}
		if t.Status == "tracking" {
			result.uploadSettings = &t.uploadSettings
		} else {
			result.Mode = stopped
		}
	}
	return result, nil
}

func (s *Server) editTracking(w http.ResponseWriter, r *http.Request, p principal) error {
	projectID := r.PathValue("projectId")
	var input uploadSettings
	if err := readJSON(w, r, 16384, &input); err != nil {
		return err
	}
	if err := input.validate(); err != nil {
		return err
	}
	ctx, trackingID := r.Context(), r.PathValue("trackingId")
	user, err := trackingUser(ctx, s.store.read(), projectID, trackingID)
	if err != nil {
		return err
	}
	var affected []string
	var result trackingView
	err = s.store.write(ctx, userLock(scopedUser(projectID, user)), func(q querySet) error {
		now := s.now()
		t, err := trackingByID(ctx, q, projectID, trackingID, now)
		if err != nil {
			return err
		}
		if t.uploadSettings == input {
			result = t
			return nil
		}
		if err = input.save(ctx, q, trackingID); err != nil {
			return err
		}
		links, err := trackedLinks(ctx, q, t)
		if err != nil {
			return err
		}
		for installationID, rev := range links {
			if !rev.Valid || t.Status != "tracking" {
				continue
			}
			i, err := loadInstallation(ctx, q, installationID)
			if err != nil {
				return err
			}
			if rev.Int64 != i.Policy.Revision {
				continue
			}
			i.Policy.Revision++
			if _, err = q.exec(ctx, "UPDATE installations SET revision=? WHERE id=?", i.Policy.Revision, i.ID); err != nil {
				return err
			}
			if err = savePolicy(ctx, q, i.ID, i.Policy); err != nil {
				return err
			}
			if _, err = q.exec(ctx, `UPDATE tracking_installations SET managed_revision=? WHERE tracking_id=? AND installation_id=?`,
				i.Policy.Revision, t.ID, i.ID); err != nil {
				return err
			}
			if err = logAction(ctx, q, i.ID, p.Subject, "tracking.policy", now, input); err != nil {
				return err
			}
			affected = append(affected, i.ID)
		}
		result, err = trackingByID(ctx, q, projectID, t.ID, now)
		return err
	})
	if err != nil {
		return err
	}
	s.events.publish(trackingListTopic(projectID))
	s.events.publishDevice(scopedUser(projectID, user), affected...)
	return writeJSON(w, 200, result)
}

func (input *uploadSettings) validate() error {
	if !validTime(input.UploadFrom) || input.IntervalSeconds < 1 || input.IntervalSeconds > 86400 {
		return fail(422, "invalid_policy", "uploadFrom and an interval of 1 to 86400 seconds are required")
	}
	input.UploadFrom = input.UploadFrom.UTC().Truncate(time.Millisecond)
	return nil
}

func (input uploadSettings) save(ctx context.Context, q querySet, trackingID string) error {
	_, err := q.exec(ctx, `INSERT INTO tracking_upload_settings(tracking_id,upload_from,interval_seconds)
            VALUES(?,?,?) ON CONFLICT(tracking_id) DO UPDATE SET upload_from=excluded.upload_from,
            interval_seconds=excluded.interval_seconds`, trackingID, input.UploadFrom.UnixNano(), input.IntervalSeconds)
	return err
}
