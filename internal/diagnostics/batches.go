package diagnostics

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

func loadReceipt(ctx context.Context, q querySet, installationID, batchID string) (receipt, string, error) {
	result := receipt{BatchID: batchID}
	var hash, ids string
	var accepted int64
	err := q.row(ctx, `SELECT command_id, fingerprint, accepted_at, record_ids FROM receipts
		WHERE installation_id = ? AND batch_id = ?`, installationID, batchID).Scan(&result.CommandID, &hash, &accepted, &ids)
	if err != nil {
		return result, "", err
	}
	result.AcceptedAt = instant(accepted)
	return result, hash, json.Unmarshal([]byte(ids), &result.AcceptedRecordIDs)
}

func (s *Server) getReceipt(w http.ResponseWriter, r *http.Request, p principal) error {
	ctx, q := r.Context(), s.store.read()
	installationID := r.PathValue("id")
	if _, err := appInstallation(ctx, q, installationID, p); err != nil {
		return err
	}
	result, _, err := loadReceipt(ctx, q, installationID, r.PathValue("batchId"))
	if err != nil {
		return notFound(err, "receipt")
	}
	return writeJSON(w, 200, result)
}

func (s *Server) acceptBatch(w http.ResponseWriter, r *http.Request, p principal) error {
	ctx, installationID, commandID := r.Context(), r.PathValue("id"), r.PathValue("commandId")
	i, err := appInstallation(ctx, s.store.read(), installationID, p)
	if err != nil {
		return err
	}
	if i.Policy.effective(s.now()) != active {
		return fail(403, "collection_disabled", "collection is disabled for this installation")
	}
	var input batch
	if err := readJSON(w, r, 4*1024*1024, &input); err != nil {
		return err
	}
	var result receipt
	var accepted bool
	err = s.store.write(ctx, userLock(scopedUser(p.ProjectID, p.Subject)), func(q querySet) error {
		i, err := appInstallation(ctx, q, installationID, p)
		if err != nil {
			return err
		}
		now := s.now()
		if i.Policy.effective(now) != active {
			return fail(403, "collection_disabled", "collection is disabled for this installation")
		}
		c, err := installationCommand(ctx, q, installationID, commandID, now)
		if err != nil {
			return err
		}
		if c.Status == cancelled || c.Status == expired || !now.Before(c.ExpiresAt) {
			return fail(410, "command_closed", "the upload command is closed")
		}
		builds, err := validateBatch(&input, i, c)
		if err != nil {
			return err
		}
		hash := fingerprint([]byte(encode(input)))
		saved, savedHash, err := loadReceipt(ctx, q, installationID, input.ID)
		if err == nil {
			if saved.CommandID != commandID || savedHash != hash {
				return fail(409, "batch_conflict", "batchId already identifies different data")
			}
			result = saved
			return nil
		}
		if !absent(err) {
			return err
		}
		if err := canUpload(i, c, now); err != nil {
			return err
		}

		var upper sql.NullInt64
		if err := q.row(ctx, "SELECT upper_sequence FROM commands WHERE id = ?", commandID).Scan(&upper); err != nil {
			return err
		}
		if upper.Valid && upper.Int64 != input.UpperSequence {
			return fail(409, "snapshot_conflict", "upperSequence differs from the original command snapshot")
		}
		if err := persistBatch(ctx, q, i, input, builds, commandID, hash, now, &result); err != nil {
			return err
		}
		if err := canUpload(i, c, s.now()); err != nil {
			return err
		}
		if _, err := q.exec(ctx, "UPDATE commands SET status = ?, updated_at = ?, upper_sequence = ? WHERE id = ?",
			uploading, now.UnixNano(), input.UpperSequence, commandID); err != nil {
			return err
		}
		_, err = q.exec(ctx, "UPDATE installations SET last_contact = ? WHERE id = ?", now.UnixNano(), installationID)
		accepted = err == nil
		return err
	})
	if err != nil {
		return err
	}
	if accepted {
		s.events.publish(logTopic{"installation", installationID}, logTopic{"user", scopedUser(p.ProjectID, p.Subject)})
		s.events.publishDevice(scopedUser(p.ProjectID, p.Subject), installationID)
		s.notifyTrackingList(ctx, p.ProjectID, p.Subject)
	}
	return writeJSON(w, 200, result)
}

func validateBatch(input *batch, i installation, c command) ([]buildMeta, error) {
	if !identifier.MatchString(input.ID) || input.UpperSequence < 1 || len(input.Records) == 0 || len(input.Records) > 500 {
		return nil, fail(422, "invalid_batch", "batchId, upperSequence and 1 to 500 records are required")
	}
	ids, sequences := map[string]bool{}, map[int64]bool{}
	builds := map[string]buildMeta{}
	for index := range input.Records {
		record := &input.Records[index]
		if err := validateRecord(record, i.ID, i.Build.ApplicationID, input.UpperSequence); err != nil {
			return nil, err
		}
		if !c.Range.includes(record.DeviceAt) || !slices.Contains(c.Types, record.Type) {
			return nil, fail(422, "record_outside_command", "record timestamp or type is outside the command")
		}
		if ids[record.ID] || sequences[record.Sequence] {
			return nil, fail(422, "invalid_batch", "records must have unique IDs and sequences within a batch")
		}
		ids[record.ID], sequences[record.Sequence] = true, true
		if previous, ok := builds[record.Build.BuildID]; ok && previous != record.Build {
			return nil, fail(409, "build_conflict", "buildId identifies different metadata")
		}
		builds[record.Build.BuildID] = record.Build
	}
	result := make([]buildMeta, 0, len(builds))
	for _, build := range builds {
		result = append(result, build)
	}
	slices.SortFunc(result, func(a, b buildMeta) int {
		switch {
		case a.BuildID < b.BuildID:
			return -1
		case a.BuildID > b.BuildID:
			return 1
		default:
			return 0
		}
	})
	return result, nil
}

func saveRecord(ctx context.Context, q querySet, r record, projectID string, now time.Time) error {
	content := encode(r)
	r.Build = r.Build.forProject(projectID)
	hash := fingerprint([]byte(content))
	var existing string
	err := q.row(ctx, "SELECT fingerprint FROM records WHERE installation_id = ? AND id = ?", r.InstallationID, r.ID).Scan(&existing)
	if err == nil {
		if existing != hash {
			return fail(409, "record_conflict", "recordId already identifies different data")
		}
		return nil
	}
	if !absent(err) {
		return err
	}

	var device any
	if r.Session.Device != nil {
		device = string(r.Session.Device)
	}
	at := r.DeviceAt.UnixNano()
	update, err := q.exec(ctx, `INSERT INTO sessions
		(installation_id, id, application_id, build_id, kind, started_at, device, first_at, last_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (installation_id, id) DO UPDATE SET device = COALESCE(sessions.device, excluded.device),
		first_at = CASE WHEN sessions.first_at < excluded.first_at THEN sessions.first_at ELSE excluded.first_at END,
		last_at = CASE WHEN sessions.last_at > excluded.last_at THEN sessions.last_at ELSE excluded.last_at END
		WHERE sessions.build_id = excluded.build_id AND sessions.kind = excluded.kind AND sessions.started_at = excluded.started_at`,
		r.InstallationID, r.Session.ID, r.Build.ApplicationID, r.Build.BuildID, r.Session.Kind, r.Session.StartedAt.UnixNano(), device, at, at)
	if err != nil {
		return err
	}
	if count, err := update.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return fail(409, "session_conflict", "sessionId already identifies different session metadata")
	}

	level, tag, message, eventName, operationID, retraceStatus := "", "", "", "", "", notRequired
	switch r.Type {
	case "log":
		level, tag, message = r.Log.Level, r.Log.Tag, r.Log.Message
	case "event":
		eventName, operationID = r.Event.Name, r.Event.OperationID
	case "exception":
		level, tag, message = "ERROR", r.Exception.Type, r.Exception.Message
		if r.Exception.StackKind == "" || r.Exception.StackKind == "jvm" {
			retraceStatus = pending
		}
	}
	insert, err := q.exec(ctx, `INSERT INTO records (installation_id, id, seq, device_at, received_at, session_id,
		application_id, build_id, kind, level, tag, message_folded, event_name, operation_id, content, fingerprint, retrace_status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		r.InstallationID, r.ID, r.Sequence, at, now.UnixNano(), r.Session.ID, r.Build.ApplicationID, r.Build.BuildID,
		r.Type, level, tag, strings.ToLower(message), eventName, operationID, content, hash, retraceStatus)
	if err != nil {
		return err
	}
	if count, err := insert.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return fail(409, "sequence_conflict", "sequence already identifies another record")
	}
	return nil
}

func persistBatch(ctx context.Context, q querySet, i installation, input batch, builds []buildMeta, commandID, hash string, now time.Time, result *receipt) error {
	installationID := i.ID
	for _, build := range builds {
		if err := ensureBuild(ctx, q, build.forProject(i.ProjectID), now); err != nil {
			return err
		}
	}

	*result = receipt{BatchID: input.ID, CommandID: commandID, AcceptedAt: now, AcceptedRecordIDs: make([]string, 0, len(input.Records))}
	for _, record := range input.Records {
		if err := saveRecord(ctx, q, record, i.ProjectID, now); err != nil {
			return err
		}
		if _, err := q.exec(ctx, `INSERT INTO command_records (command_id, installation_id, record_id)
				VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, commandID, installationID, record.ID); err != nil {
			return err
		}
		result.AcceptedRecordIDs = append(result.AcceptedRecordIDs, record.ID)
	}
	if _, err := q.exec(ctx, `INSERT INTO receipts (installation_id, batch_id, command_id, fingerprint, accepted_at, record_ids)
			VALUES (?, ?, ?, ?, ?, ?)`, installationID, input.ID, commandID, hash, now.UnixNano(), encode(result.AcceptedRecordIDs)); err != nil {
		return err
	}
	return nil
}

// An empty upload checks the current revision even if the date filter excludes the whole buffer.
func (s *Server) uploadLogs(w http.ResponseWriter, r *http.Request, p principal) error {
	var input struct {
		Revision int64           `json:"revision"`
		Device   json.RawMessage `json:"device"`
		Batch    *batch          `json:"batch"`
	}
	if p.ProjectID == "" {
		return fail(403, "project_required", "project credentials required")
	}
	if err := readJSON(w, r, 4*1024*1024, &input); err != nil {
		return err
	}
	if !normalizeObject(&input.Device, false) {
		return fail(422, "invalid_device", "device object required")
	}
	ctx, installationID := r.Context(), r.PathValue("id")
	var conflict *controlResponse
	var result receipt
	var accepted bool
	err := s.store.write(ctx, userLock(scopedUser(p.ProjectID, p.Subject)), func(q querySet) error {
		i, err := appInstallation(ctx, q, installationID, p)
		if err != nil {
			return err
		}
		now := s.now()
		current, err := devicePolicy(ctx, q, i, now)
		if err != nil {
			return err
		}
		if current.Mode != active || current.Revision != input.Revision {
			conflict = &current
			return nil
		}
		if _, err = q.exec(ctx, `UPDATE installations SET last_contact=?,device=?,applied_revision=?,applied_at=? WHERE id=?`,
			now.UnixNano(), encode(input.Device), input.Revision, now.UnixNano(), i.ID); err != nil {
			return err
		}
		b := input.Batch
		if b == nil {
			return nil
		}
		scope := command{Range: interval{current.UploadFrom, time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)}, Types: kinds}
		builds, err := validateBatch(b, i, scope)
		if err != nil {
			return err
		}
		hash := fingerprint([]byte(encode(b)))
		saved, previous, err := loadReceipt(ctx, q, i.ID, b.ID)
		if err == nil {
			if hash != previous {
				return fail(409, "batch_conflict", "batchId already identifies different data")
			}
			result = saved
			return nil
		}
		if !absent(err) {
			return err
		}
		// Store a completed entry for the upload history. Nothing is placed in the command queue.
		first, last := b.Records[0].DeviceAt, b.Records[0].DeviceAt
		for _, entry := range b.Records {
			if entry.DeviceAt.Before(first) {
				first = entry.DeviceAt
			}
			if entry.DeviceAt.After(last) {
				last = entry.DeviceAt
			}
		}
		dates := interval{first, last.Add(time.Nanosecond)}
		summary := commandResult{Status: "complete", Count: int64(len(b.Records)), Range: &dates}
		historyID := id()
		if _, err = q.exec(ctx, `INSERT INTO commands
            (id,installation_id,from_at,to_at,expires_at,types,status,created_at,updated_at,source,upper_sequence,result)
            VALUES(?,?,?,?,?,?,'complete',?,?,'tracking',?,?)`, historyID, i.ID, dates.From.UnixNano(), dates.To.UnixNano(),
			now.UnixNano(), encode(kinds), now.UnixNano(), now.UnixNano(), b.UpperSequence, encode(summary)); err != nil {
			return err
		}
		if err = persistBatch(ctx, q, i, *b, builds, historyID, hash, now, &result); err != nil {
			return err
		}
		accepted = true
		return nil
	})
	if err != nil {
		return err
	}
	if conflict != nil {
		return writeJSON(w, 409, map[string]any{"code": "policy_changed", "policy": conflict})
	}
	if accepted {
		s.events.publish(logTopic{"installation", installationID}, logTopic{"user", scopedUser(p.ProjectID, p.Subject)})
	}
	s.events.publishDevice(scopedUser(p.ProjectID, p.Subject), installationID)
	s.notifyTrackingList(ctx, p.ProjectID, p.Subject)
	return writeJSON(w, 200, result)
}
