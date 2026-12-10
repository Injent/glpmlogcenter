package diagnostics

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	AppIssuer     string
	AppSigningKey []byte
	OperatorKeys  map[string]string
	CIKeys        map[string]string
}

type Server struct {
	store  *Store
	config Config
	now    func() time.Time
	mux    *http.ServeMux
}

type principal struct {
	Subject  string
	DeviceID string
}

type handler func(http.ResponseWriter, *http.Request, principal) error

type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func fail(status int, code, message string) error {
	return &apiError{status, code, message}
}

func NewServer(store *Store, config Config) (*Server, error) {
	if !containsText(config.AppIssuer, 512) || len(config.AppSigningKey) < 32 ||
		len(config.OperatorKeys) == 0 || len(config.CIKeys) == 0 {
		return nil, errors.New("app issuer, app signing key and separate operator and CI keys are required")
	}
	seen := map[string]bool{string(config.AppSigningKey): true}
	for _, keys := range []map[string]string{config.OperatorKeys, config.CIKeys} {
		for name, key := range keys {
			if !containsText(name, 128) || len(key) < 32 || strings.ContainsAny(key, " \t\r\n") || seen[key] {
				return nil, errors.New("operator and CI keys must be distinct, have at least 32 characters and contain no whitespace")
			}
			seen[key] = true
		}
	}

	s := &Server{store, config, func() time.Time { return time.Now().UTC() }, http.NewServeMux()}
	s.route("POST /v1/installations", "app", s.register)
	s.route("GET /v1/installations/{id}/control", "app", s.control)
	s.route("POST /v1/installations/{id}/commands/{commandId}/batches", "app", s.acceptBatch)
	s.route("GET /v1/installations/{id}/batches/{batchId}/receipt", "app", s.getReceipt)
	s.route("POST /v1/installations/{id}/commands/{commandId}/result", "app", s.finishCommand)
	s.route("GET /v1/admin/me", "operator", func(w http.ResponseWriter, _ *http.Request, p principal) error {
		return writeJSON(w, 200, map[string]string{"operator": p.Subject})
	})
	s.route("GET /v1/admin/installations", "operator", s.findInstallations)
	s.route("GET /v1/admin/tracking", "operator", s.listTracking)
	s.route("POST /v1/admin/tracking", "operator", s.startTracking)
	s.route("GET /v1/admin/tracking/{trackingId}", "operator", s.getTracking)
	s.route("POST /v1/admin/tracking/{trackingId}/stop", "operator", s.stopTracking)
	s.route("GET /v1/admin/tracking/{trackingId}/installations", "operator", s.trackedInstallations)
	s.route("GET /v1/admin/tracking/{trackingId}/records", "operator", s.trackedRecords)
	s.route("GET /v1/admin/installations/{id}", "operator", s.installationView)
	s.route("PUT /v1/admin/installations/{id}/policy", "operator", s.setPolicy)
	s.route("POST /v1/admin/installations/{id}/commands", "operator", s.createCommand)
	s.route("GET /v1/admin/installations/{id}/commands", "operator", s.listCommands)
	s.route("GET /v1/admin/commands/{commandId}", "operator", s.getCommand)
	s.route("GET /v1/admin/installations/{id}/sessions", "operator", s.listSessions)
	s.route("GET /v1/admin/installations/{id}/records", "operator", s.listRecords)
	s.route("GET /v1/admin/installations/{id}/audit", "operator", s.listAudit)
	s.route("GET /v1/admin/builds", "operator", s.listBuilds)
	s.route("PUT /v1/builds/{buildId}/mapping", "ci", s.putMapping)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.store.db.PingContext(ctx); err != nil {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) route(pattern, role string, handle handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		p, err := s.authenticate(r, role)
		if err == nil {
			err = handle(w, r, p)
		}
		if err == nil {
			return
		}
		var response *apiError
		if !errors.As(err, &response) {
			slog.Error("request failed", "method", r.Method, "route", pattern, "error", err)
			response = &apiError{500, "internal_error", "operation failed"}
		}
		if response.Status == 401 {
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		_ = writeJSON(w, response.Status, response)
	})
}

func (s *Server) authenticate(r *http.Request, role string) (principal, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" || len(token) > 8192 {
		return principal{}, fail(401, "unauthorized", "valid bearer credentials are required")
	}
	switch role {
	case "app":
		if p, ok := s.appPrincipal(token); ok {
			values := r.Header.Values("X-User-Id")
			if len(values) != 1 || values[0] != p.Subject {
				return principal{}, fail(403, "user_header_mismatch", "X-User-Id must match the authenticated user")
			}
			return p, nil
		}
	case "operator", "ci":
		keys := s.config.OperatorKeys
		if role == "ci" {
			keys = s.config.CIKeys
		}
		provided := sha256.Sum256([]byte(token))
		for name, key := range keys {
			expected := sha256.Sum256([]byte(key))
			if subtle.ConstantTimeCompare(provided[:], expected[:]) == 1 {
				return principal{Subject: name}, nil
			}
		}
	}
	return principal{}, fail(401, "unauthorized", "valid bearer credentials are required")
}

func (s *Server) appPrincipal(token string) (principal, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return principal{}, false
	}
	decode := base64.RawURLEncoding.DecodeString
	mac := hmac.New(sha256.New, s.config.AppSigningKey)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := decode(parts[2])
	if err != nil || !hmac.Equal(mac.Sum(nil), sig) {
		return principal{}, false
	}
	var header struct {
		Alg string `json:"alg"`
	}
	value, err := decode(parts[0])
	if err != nil || json.Unmarshal(value, &header) != nil || header.Alg != "HS256" {
		return principal{}, false
	}
	var claims struct {
		Issuer    string          `json:"iss"`
		Audience  json.RawMessage `json:"aud"`
		Subject   string          `json:"sub"`
		DeviceID  string          `json:"device_id"`
		ExpiresAt int64           `json:"exp"`
		NotBefore int64           `json:"nbf"`
	}
	value, err = decode(parts[1])
	if err != nil || json.Unmarshal(value, &claims) != nil {
		return principal{}, false
	}
	now := s.now().Unix()
	if claims.Issuer != s.config.AppIssuer || !appAudience(claims.Audience) ||
		!containsText(claims.Subject, 256) || !identifier.MatchString(claims.DeviceID) ||
		claims.ExpiresAt <= now || claims.NotBefore > now {
		return principal{}, false
	}
	return principal{claims.Subject, claims.DeviceID}, true
}

func appAudience(raw json.RawMessage) bool {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return single == "glpm-diagnostics"
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		for _, value := range many {
			if value == "glpm-diagnostics" {
				return true
			}
		}
	}
	return false
}

func readJSON(w http.ResponseWriter, r *http.Request, limit int64, into any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if err = decoder.Decode(new(any)); err == io.EOF {
			return nil
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return fail(413, "body_too_large", "request body exceeds the allowed size")
	}
	return fail(400, "invalid_json", "invalid JSON request body")
}

func writeJSON(w http.ResponseWriter, status int, value any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(value)
}

func notFound(err error, entity string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fail(404, "not_found", entity+" was not found")
	}
	return err
}

type page[T any] struct {
	Items      []T  `json:"items"`
	NextOffset *int `json:"nextOffset"`
}

func readPage(r *http.Request) (limit, offset int, err error) {
	limit = 50
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			return 0, 0, fail(400, "invalid_page", "limit must be between 1 and 100")
		}
	}
	if value := r.URL.Query().Get("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil || offset < 0 || offset > 2147483647 {
			return 0, 0, fail(400, "invalid_page", "invalid offset")
		}
	}
	return limit, offset, nil
}

func scanPage[T any](ctx context.Context, w http.ResponseWriter, r *http.Request, q querySet, statement string, args []any, scan func(scanner) (T, error)) error {
	limit, offset, err := readPage(r)
	if err != nil {
		return err
	}
	rows, err := q.rows(ctx, statement+" LIMIT ? OFFSET ?", append(args, limit+1, offset)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	result := page[T]{Items: make([]T, 0, limit)}
	for rows.Next() {
		if len(result.Items) == limit {
			next := offset + limit
			result.NextOffset = &next
			break
		}
		item, err := scan(rows)
		if err != nil {
			return err
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return writeJSON(w, 200, result)
}

func parseTime(value string) (time.Time, error) {
	stamp, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !validTime(stamp) {
		return time.Time{}, fail(400, "invalid_time", fmt.Sprintf("invalid ISO 8601 timestamp: %q", value))
	}
	return stamp.UTC(), nil
}
