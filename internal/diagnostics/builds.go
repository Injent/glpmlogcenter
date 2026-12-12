package diagnostics

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func ensureBuild(ctx context.Context, q querySet, build buildMeta, now time.Time) error {
	if _, err := q.exec(ctx, `INSERT INTO builds (application_id, build_id, variant, version_code, version_name, created_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`, build.ApplicationID, build.BuildID, build.Variant,
		build.VersionCode, build.VersionName, now.UnixNano()); err != nil {
		return err
	}
	var saved buildMeta
	saved.ApplicationID, saved.BuildID = build.ApplicationID, build.BuildID
	err := q.row(ctx, "SELECT variant, version_code, version_name FROM builds WHERE application_id = ? AND build_id = ?",
		build.ApplicationID, build.BuildID).Scan(&saved.Variant, &saved.VersionCode, &saved.VersionName)
	if err != nil {
		return err
	}
	if saved != build {
		return fail(409, "build_conflict", "buildId identifies different metadata for this application")
	}
	return nil
}

func (s *Server) putMapping(w http.ResponseWriter, r *http.Request, p principal) error {
	code, err := strconv.ParseInt(r.Header.Get("X-Version-Code"), 10, 64)
	build := buildMeta{
		ApplicationID: r.Header.Get("X-Application-Id"),
		BuildID:       r.PathValue("buildId"),
		Variant:       r.Header.Get("X-Build-Variant"),
		VersionCode:   code,
		VersionName:   r.Header.Get("X-Version-Name"),
	}
	hash := strings.ToLower(r.Header.Get("X-Mapping-Sha256"))
	if err != nil || !build.valid() || len(hash) != 64 {
		return fail(422, "invalid_mapping_metadata", "build metadata and a SHA-256 digest are required")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024*1024))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return fail(413, "body_too_large", "mapping exceeds 64 MiB")
	}
	if err != nil {
		return err
	}
	if len(data) == 0 || fingerprint(data) != hash {
		return fail(422, "mapping_digest_mismatch", "mapping body must be nonempty and match its SHA-256 digest")
	}
	ctx := r.Context()
	projectID := r.PathValue("projectId")
	stored := build.forProject(projectID)
	lock := "build:" + build.ApplicationID + ":" + build.BuildID
	if projectID != "" {
		lock = projectLock(projectID)
	}
	err = s.store.write(ctx, lock, func(q querySet) error {
		if projectID != "" {
			if err := checkProjectKey(ctx, q, p, projectMappingKey); err != nil {
				return err
			}
		}
		now := s.now()
		if err := ensureBuild(ctx, q, stored, now); err != nil {
			return err
		}
		var current sql.NullString
		err := q.row(ctx, "SELECT mapping_sha FROM builds WHERE application_id = ? AND build_id = ?",
			stored.ApplicationID, stored.BuildID).Scan(&current)
		if err != nil {
			return err
		}
		if current.Valid {
			if current.String != hash {
				return fail(409, "mapping_conflict", "another mapping is already registered for this build")
			}
			return nil
		}
		if _, err := q.exec(ctx, `UPDATE builds SET mapping_sha = ?, mapping = ?, mapping_at = ?
			WHERE application_id = ? AND build_id = ?`, hash, data, now.UnixNano(), stored.ApplicationID, stored.BuildID); err != nil {
			return err
		}
		if projectID != "" {
			return nil
		}
		_, err = q.exec(ctx, `UPDATE records SET retrace_status = ? WHERE application_id = ?
			AND build_id = ? AND retrace_status = ?`, pending, build.ApplicationID, build.BuildID, mappingMiss)
		return err
	})
	if err != nil {
		return err
	}
	return writeJSON(w, 200, struct {
		buildMeta
		SHA256 string `json:"sha256"`
	}{build, hash})
}

type buildView struct {
	buildMeta
	MappingStatus string     `json:"mappingStatus"`
	MappingSHA    *string    `json:"mappingSha256"`
	MappingAt     *time.Time `json:"mappingAt"`
	WaitingStacks int64      `json:"waitingStacks"`
	FailedStacks  int64      `json:"failedStacks"`
}

func (s *Server) listBuilds(w http.ResponseWriter, r *http.Request, _ principal) error {
	query := r.URL.Query()
	ctx, q := r.Context(), s.store.read()
	projectID := query.Get("projectId")
	var prefix string
	stackTable := "records"
	var f filters
	if projectID == "" {
		f.add("b.application_id NOT LIKE '%/%'")
	} else {
		if err := ensureProject(ctx, q, projectID); err != nil {
			return err
		}
		prefix = projectBuildPrefix(projectID)
		stackTable = "(SELECT application_id, build_id, retrace_status FROM project_log_stacks UNION ALL SELECT application_id, build_id, retrace_status FROM records)"
		f.add("b.application_id LIKE ?", prefix+"%")
	}
	if buildID := query.Get("buildId"); buildID != "" {
		if !identifier.MatchString(buildID) {
			return fail(400, "invalid_filter", "invalid buildId")
		}
		f.add("b.build_id = ?", buildID)
	}
	if version := query.Get("versionCode"); version != "" {
		value, err := strconv.ParseInt(version, 10, 64)
		if err != nil || value < 1 {
			return fail(400, "invalid_filter", "versionCode must be positive")
		}
		f.add("b.version_code = ?", value)
	}
	if value := query.Get("applicationId"); value != "" {
		f.add("b.application_id = ?", prefix+value)
	}
	return scanPage(ctx, w, r, q, `SELECT b.application_id, b.build_id, b.variant, b.version_code,
		b.version_name, b.mapping_sha, b.mapping_at,
		(SELECT COUNT(*) FROM `+stackTable+` r WHERE r.application_id = b.application_id AND r.build_id = b.build_id
			AND r.retrace_status IN ('pending', 'mapping_missing')),
		(SELECT COUNT(*) FROM `+stackTable+` r WHERE r.application_id = b.application_id AND r.build_id = b.build_id
			AND r.retrace_status = 'failed') FROM builds b`+f.where()+" ORDER BY b.created_at DESC, b.application_id, b.build_id",
		f.args, func(row scanner) (buildView, error) {
			var b buildView
			var at sql.NullInt64
			err := row.Scan(&b.ApplicationID, &b.BuildID, &b.Variant, &b.VersionCode, &b.VersionName, &b.MappingSHA,
				&at, &b.WaitingStacks, &b.FailedStacks)
			b.ApplicationID = strings.TrimPrefix(b.ApplicationID, prefix)
			b.MappingAt = nullableInstant(at)
			b.MappingStatus = "missing"
			if b.MappingSHA != nil {
				b.MappingStatus = "available"
			}
			return b, err
		})
}
