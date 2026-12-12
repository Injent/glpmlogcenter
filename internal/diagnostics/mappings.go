package diagnostics

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	maxMappingWire = 64 << 20
	maxMappingSize = 256 << 20
	mappingsToKeep = 5
	// Scoped application IDs are "<32 hex digits>/package". Keep the slash
	// so a legacy package can never collide with a project's storage key.
	mappingScope = `CASE WHEN substr(b.application_id,33,1)='/' THEN substr(b.application_id,1,33) ELSE b.application_id END`
	mappingJoin  = ` LEFT JOIN mapping_blobs m ON b.mapping_at IS NOT NULL AND m.sha=b.mapping_sha AND m.scope=` + mappingScope
)

func compressMapping(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err = zw.Write(data); err != nil {
		return nil, err
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Validate the entire stream (including gzip CRC) without keeping the
// uncompressed mapping in memory. Retrace uses the same bound on disk.
func expandMapping(dst io.Writer, data []byte, limit int64) (int64, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	n, err := io.Copy(dst, io.LimitReader(zr, limit+1))
	if n > limit {
		return n, fail(413, "body_too_large", "uncompressed mapping exceeds 256 MiB")
	}
	return n, err
}

func readMapping(w http.ResponseWriter, r *http.Request, hash string) ([]byte, error) {
	encoding := strings.ToLower(strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ",")))
	if encoding != "" && encoding != "identity" && encoding != "gzip" {
		return nil, fail(415, "unsupported_encoding", "expected gzip or identity")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMappingWire))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, fail(413, "body_too_large", "mapping request exceeds 64 MiB")
	}
	if err != nil {
		return nil, err
	}
	mismatch := fail(422, "mapping_digest_mismatch", "mapping body must be nonempty and match its SHA-256 digest")
	if encoding != "gzip" {
		if len(data) == 0 || fingerprint(data) != hash {
			return nil, mismatch
		}
		return compressMapping(data)
	}
	digest := sha256.New()
	n, err := expandMapping(digest, data, maxMappingSize)
	if err != nil {
		var problem *apiError
		if errors.As(err, &problem) {
			return nil, err
		}
		return nil, fail(400, "invalid_gzip", "invalid gzip mapping")
	}
	if n == 0 || hex.EncodeToString(digest.Sum(nil)) != hash {
		return nil, mismatch
	}
	return data, nil
}

func saveMappingBlob(ctx context.Context, q querySet, scope, hash string, data []byte) error {
	_, err := q.exec(ctx, `INSERT INTO mapping_blobs(scope,sha,content) VALUES (?,?,?)
        ON CONFLICT(scope,sha) DO NOTHING`, scope, hash, data)
	return err
}

func pruneMappings(ctx context.Context, q querySet, scope string) error {
	// Keep the original SHA even after eviction to detect conflicting retries.
	_, err := q.exec(ctx, `UPDATE builds SET mapping_at=NULL, mapping=NULL WHERE (application_id,build_id) IN (
        SELECT application_id,build_id FROM (
            SELECT b.application_id,b.build_id,ROW_NUMBER() OVER (ORDER BY b.mapping_at DESC,b.created_at DESC,b.application_id,b.build_id) AS position
            FROM builds b WHERE b.mapping_at IS NOT NULL AND `+mappingScope+`=?
        ) ranked WHERE position>?)`, scope, mappingsToKeep)
	if err != nil {
		return err
	}
	_, err = q.exec(ctx, `DELETE FROM mapping_blobs WHERE scope=? AND sha NOT IN (
        SELECT b.mapping_sha FROM builds b WHERE b.mapping_at IS NOT NULL AND b.mapping_sha IS NOT NULL AND `+mappingScope+`=?)`, scope, scope)
	return err
}

// Old releases stored raw mappings inline. Only migrate retained files, one
// at a time, in the schema transaction. NULL makes subsequent starts a no-op.
func migrateMappings(ctx context.Context, q querySet) error {
	rows, err := q.rows(ctx, `SELECT DISTINCT `+mappingScope+` FROM builds b WHERE b.mapping IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var scopes []string
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return err
		}
		scopes = append(scopes, scope)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, scope := range scopes {
		if err := pruneMappings(ctx, q, scope); err != nil {
			return err
		}
		for {
			var hash string
			var raw []byte
			err := q.row(ctx, `SELECT b.mapping_sha,b.mapping FROM builds b WHERE b.mapping IS NOT NULL AND `+mappingScope+`=? LIMIT 1`, scope).Scan(&hash, &raw)
			if absent(err) {
				break
			}
			if err != nil {
				return err
			}
			data, err := compressMapping(raw)
			if err != nil {
				return err
			}
			if err = saveMappingBlob(ctx, q, scope, hash, data); err != nil {
				return err
			}
			if _, err = q.exec(ctx, `UPDATE builds AS b SET mapping=NULL WHERE b.mapping_sha=? AND `+mappingScope+`=?`, hash, scope); err != nil {
				return err
			}
		}
	}
	return nil
}
