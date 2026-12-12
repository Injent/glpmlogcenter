package diagnostics

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
)

const (
	projectLogKey     = "logs"
	projectMappingKey = "mapping"
)

type projectKeys struct {
	Logs    string `json:"logs"`
	Mapping string `json:"mapping"`
}

func (s *Server) projectKeyCipher() (cipher.AEAD, error) {
	mac := hmac.New(sha256.New, s.config.AppSigningKey)
	mac.Write([]byte("logcenter project access keys"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Server) saveProjectKey(ctx context.Context, q querySet, projectID, kind string) (string, error) {
	key := "lc_" + id() + id()
	cipher, err := s.projectKeyCipher()
	if err != nil {
		return "", err
	}
	sealed := cipher.Seal(nil, nil, []byte(key), []byte(projectID+":"+kind))
	hash := fingerprint([]byte(key))
	if _, err := q.exec(ctx, `INSERT INTO project_access_keys (project_id, kind, secret, key_hash)
		VALUES (?, ?, ?, ?) ON CONFLICT (project_id, kind)
		DO UPDATE SET secret = excluded.secret, key_hash = excluded.key_hash`,
		projectID, kind, base64.RawStdEncoding.EncodeToString(sealed), hash); err != nil {
		return "", err
	}
	if kind == projectLogKey {
		_, err = q.exec(ctx, "UPDATE projects SET ingest_key_hash = ? WHERE id = ?", hash, projectID)
	}
	return key, err
}

func (s *Server) getProjectKeys(w http.ResponseWriter, r *http.Request, _ principal) error {
	ctx, q := r.Context(), s.store.read()
	projectID := r.PathValue("projectId")
	var logs, mapping string
	err := q.row(ctx, `SELECT COALESCE(l.secret, ''), COALESCE(m.secret, '') FROM projects p
		LEFT JOIN project_access_keys l ON l.project_id = p.id AND l.kind = ?
		LEFT JOIN project_access_keys m ON m.project_id = p.id AND m.kind = ?
		WHERE p.id = ?`, projectLogKey, projectMappingKey, projectID).Scan(&logs, &mapping)
	if err != nil {
		return notFound(err, "project")
	}
	cipher, err := s.projectKeyCipher()
	if err != nil {
		return err
	}
	open := func(kind, value string) string {
		if value == "" {
			return ""
		}
		sealed, err := base64.RawStdEncoding.DecodeString(value)
		if err != nil {
			return ""
		}
		// If the server signing key changed, the operator can reissue the affected key.
		plain, err := cipher.Open(nil, nil, sealed, []byte(projectID+":"+kind))
		if err != nil {
			return ""
		}
		return string(plain)
	}
	return writeJSON(w, 200, projectKeys{Logs: open(projectLogKey, logs), Mapping: open(projectMappingKey, mapping)})
}

func (s *Server) rotateProjectKey(w http.ResponseWriter, r *http.Request, _ principal) error {
	kind := r.PathValue("kind")
	if kind == "" {
		kind = projectLogKey
	}
	if kind != projectLogKey && kind != projectMappingKey {
		return fail(404, "not_found", "unknown project key")
	}
	ctx, projectID := r.Context(), r.PathValue("projectId")
	var key string
	err := s.store.write(ctx, projectLock(projectID), func(q querySet) error {
		if err := ensureProject(ctx, q, projectID); err != nil {
			return err
		}
		var err error
		key, err = s.saveProjectKey(ctx, q, projectID, kind)
		return err
	})
	if err != nil {
		return err
	}
	return writeJSON(w, 200, projectKey{key})
}

func checkProjectKey(ctx context.Context, q querySet, p principal, kind string) error {
	var expected string
	var err error
	if kind == projectLogKey {
		err = q.row(ctx, "SELECT ingest_key_hash FROM projects WHERE id = ?", p.Subject).Scan(&expected)
	} else {
		err = q.row(ctx, "SELECT key_hash FROM project_access_keys WHERE project_id = ? AND kind = ?", p.Subject, kind).Scan(&expected)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(expected), []byte(p.ProjectKeyHash)) != 1 {
		return fail(401, "unauthorized", "valid project credentials are required")
	}
	return nil
}
