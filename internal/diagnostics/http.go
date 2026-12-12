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
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
	events logEvents
}

type principal struct {
	Subject        string
	DeviceID       string
	ProjectKeyHash string
	ProjectID      string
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

	s := &Server{
		store: store, config: config, now: func() time.Time { return time.Now().UTC() },
		mux: http.NewServeMux(), events: logEvents{done: make(chan struct{})},
	}
	s.route("POST /v1/installations", "app", s.register)
	s.route("POST /v1/installations/{id}/uploads", "app", s.uploadLogs)
	s.route("GET /v1/installations/{id}/control", "app", s.control)
	s.route("POST /v1/installations/{id}/commands/{commandId}/batches", "app", s.acceptBatch)
	s.route("GET /v1/installations/{id}/batches/{batchId}/receipt", "app", s.getReceipt)
	s.route("POST /v1/installations/{id}/commands/{commandId}/result", "app", s.finishCommand)
	s.route("GET /v1/admin/me", "operator", func(w http.ResponseWriter, _ *http.Request, p principal) error {
		return writeJSON(w, 200, map[string]string{"operator": p.Subject})
	})
	s.route("POST /v1/admin/session", "operator-login", s.startOperatorSession)
	s.route("DELETE /v1/admin/session", "operator", s.endOperatorSession)
	s.route("GET /v1/admin/projects", "operator", s.listProjects)
	s.route("POST /v1/admin/projects", "operator", s.createProject)
	s.route("GET /v1/admin/projects/{projectId}/keys", "operator", s.getProjectKeys)
	s.route("POST /v1/admin/projects/{projectId}/keys/{kind}", "operator", s.rotateProjectKey)
	s.route("POST /v1/admin/projects/{projectId}/key", "operator", s.rotateProjectKey)
	s.route("DELETE /v1/admin/projects/{projectId}", "operator", s.deleteProject)
	s.route("GET /v1/admin/projects/{projectId}/logs", "operator", s.listProjectLogs)
	s.deviceRoute("GET /v1/admin/log-stream", s.streamLogs)
	s.route("POST /v1/projects/{projectId}/logs", "project", s.ingestProjectLogs)
	s.route("PUT /v1/projects/{projectId}/builds/{buildId}/mapping", "project-mapping", s.putMapping)
	s.deviceRoute("GET /v1/admin/installations", s.findInstallations)
	s.deviceRoute("GET /v1/admin/tracking", s.listTracking)
	s.deviceRoute("POST /v1/admin/tracking", s.startTracking)
	s.deviceRoute("PUT /v1/admin/tracking/{trackingId}/policy", s.editTracking)
	s.deviceRoute("GET /v1/admin/tracking/{trackingId}", s.getTracking)
	s.deviceRoute("POST /v1/admin/tracking/{trackingId}/stop", s.stopTracking)
	s.deviceRoute("GET /v1/admin/tracking/{trackingId}/installations", s.trackedInstallations)
	s.deviceRoute("GET /v1/admin/tracking/{trackingId}/records", s.trackedRecords)
	s.deviceRoute("GET /v1/admin/installations/{id}", s.installationView)
	s.deviceRoute("PUT /v1/admin/installations/{id}/policy", s.setPolicy)
	s.deviceRoute("POST /v1/admin/installations/{id}/commands", s.createCommand)
	s.deviceRoute("GET /v1/admin/installations/{id}/commands", s.listCommands)
	s.deviceRoute("GET /v1/admin/commands/{commandId}", s.getCommand)
	s.deviceRoute("GET /v1/admin/installations/{id}/sessions", s.listSessions)
	s.deviceRoute("GET /v1/admin/installations/{id}/records", s.listRecords)
	s.deviceRoute("GET /v1/admin/installations/{id}/audit", s.listAudit)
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
		p, err := s.authenticate(w, r, role)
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

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, role string) (principal, error) {
	if role == "operator" && r.Header.Get("Authorization") == "" {
		return s.authenticateOperatorSession(w, r)
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" || len(token) > 8192 {
		return principal{}, fail(401, "unauthorized", "valid bearer credentials are required")
	}
	switch role {
	case "project", "project-mapping":
		p := principal{Subject: r.PathValue("projectId"), ProjectKeyHash: fingerprint([]byte(token))}
		kind := projectLogKey
		if role == "project-mapping" {
			kind = projectMappingKey
		}
		return p, checkProjectKey(r.Context(), s.store.read(), p, kind)
	case "app":
		if projectID := r.Header.Get("X-Project-Id"); projectID != "" {
			p := principal{Subject: projectID, ProjectKeyHash: fingerprint([]byte(token))}
			if err := checkProjectKey(r.Context(), s.store.read(), p, projectLogKey); err != nil {
				return principal{}, err
			}
			user, err := url.PathUnescape(r.Header.Get("X-User-Id-Encoded"))
			device := r.Header.Get("X-Device-Id")
			if err != nil || !utf8.ValidString(user) || !containsText(user, 256) || !identifier.MatchString(device) {
				return principal{}, fail(400, "invalid_binding", "valid user and device identifiers are required")
			}
			return principal{Subject: user, DeviceID: device, ProjectID: projectID}, nil
		}
		if p, ok := s.appPrincipal(token); ok {
			values := r.Header.Values("X-User-Id")
			if len(values) != 1 || values[0] != p.Subject {
				return principal{}, fail(403, "user_header_mismatch", "X-User-Id must match the authenticated user")
			}
			return p, nil
		}
	case "operator", "operator-login", "ci":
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
	return principal{Subject: claims.Subject, DeviceID: claims.DeviceID}, true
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

// Unprefixed routes are reserved for legacy clients without a project.
func (s *Server) deviceRoute(pattern string, handle handler) {
	scoped := func(w http.ResponseWriter, r *http.Request, p principal) error {
		ctx, q := r.Context(), s.store.read()
		project := r.PathValue("projectId")
		if project != "" {
			if err := ensureProject(ctx, q, project); err != nil {
				return err
			}
		}
		if device := r.PathValue("id"); device != "" {
			if err := ensureDeviceScope(ctx, q, project, device); err != nil {
				return err
			}
		}
		if command := r.PathValue("commandId"); command != "" {
			var found string
			if err := q.row(ctx, `SELECT c.id FROM commands c JOIN installations i ON c.installation_id=i.id
                WHERE c.id=? AND COALESCE(i.project_id,'')=?`, command, project).Scan(&found); err != nil {
				return notFound(err, "command")
			}
		}
		return handle(w, r, p)
	}
	s.route(pattern, "operator", scoped)
	s.route(strings.Replace(pattern, "/admin/", "/admin/projects/{projectId}/", 1), "operator", scoped)
}

func ensureDeviceScope(ctx context.Context, q querySet, project, device string) error {
	var found string
	return notFound(q.row(ctx, "SELECT id FROM installations WHERE id=? AND COALESCE(project_id,'')=?", device, project).Scan(&found), "installation")
}
