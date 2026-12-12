package diagnostics

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const operatorKey = "test-operator-credential-0123456789"
const ciKey = "test-ci-credential-0123456789abcdef"

func TestDiagnosticProtocol(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testDiagnosticProtocol(t, "") })
	t.Run("tracking-sqlite", func(t *testing.T) { testTracking(t, "") })
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		t.Run("postgres", func(t *testing.T) { testDiagnosticProtocol(t, testSchema(t, dsn)) })
		t.Run("tracking-postgres", func(t *testing.T) { testTracking(t, testSchema(t, dsn)) })
	}
}

func testSchema(t *testing.T, dsn string) string {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "logcenter_test_" + id()
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer db.Close()
		if _, err := db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	value, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := value.Query()
	query.Set("search_path", schema)
	value.RawQuery = query.Encode()
	return value.String()
}

func testDiagnosticProtocol(t *testing.T, dsn string) {
	now := time.Date(2026, 1, 21, 12, 0, 0, 0, time.UTC)
	store, err := OpenStore(context.Background(), dsn, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	key := []byte("test-app-signing-key-with-32-bytes")
	server, err := NewServer(store, Config{
		AppIssuer: "test-glpm", AppSigningKey: key,
		OperatorKeys: map[string]string{"operator": operatorKey}, CIKeys: map[string]string{"ci": ciKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.now = func() time.Time { return now }
	appKey := appToken(key, "glpm-user", now)
	otherKey := appToken(key, "other-user", now)

	build := buildMeta{"ru.rcfh.aas", "release-first", "standaloneRelease", 142, "1.42"}
	request := map[string]any{"build": build, "device": map[string]any{"model": "Test", "androidVersion": "15"}}
	var registered map[string]string
	readResponse(t, call(t, server, "POST", "/v1/installations", appKey, request, 201), &registered)
	installationID := registered["installationId"]
	readResponse(t, call(t, server, "POST", "/v1/installations", appKey, request, 200), &registered)
	if registered["installationId"] != installationID {
		t.Fatal("registration retry changed the installation ID")
	}
	readResponse(t, call(t, server, "POST", "/v1/installations", otherKey, request, 201), &registered)
	if registered["installationId"] == installationID {
		t.Fatal("account change reused installation ID")
	}

	admin := "/v1/admin/installations/" + installationID
	app := "/v1/installations/" + installationID
	call(t, server, "GET", app+"/control", otherKey, nil, 404)
	call(t, server, "GET", "/v1/admin/installations?userId=glpm-user", ciKey, nil, 401)
	var matches page[installation]
	readResponse(t, call(t, server, "GET", "/v1/admin/installations?userId=glpm-user", operatorKey, nil, 200), &matches)
	if len(matches.Items) != 1 || matches.Items[0].ID != installationID || matches.Items[0].Policy.Mode != localOnly {
		t.Fatalf("unexpected search response: %+v", matches)
	}
	requested := interval{now.Add(-3 * time.Hour), now.Add(-time.Hour)}
	requestCommand := map[string]any{"from": requested.From, "to": requested.To, "expiresAt": now.Add(3 * time.Hour), "types": kinds}
	assertCode(t, call(t, server, "POST", admin+"/commands", operatorKey, requestCommand, 403), "collection_disabled")
	call(t, server, "PUT", admin+"/policy", operatorKey, map[string]any{"mode": active, "expiresAt": now.Add(time.Hour)}, 200)

	var command command
	readResponse(t, call(t, server, "POST", admin+"/commands", operatorKey, requestCommand, 201), &command)
	if command.Status != waiting || !command.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("unexpected command: %+v", command)
	}
	buffer := interval{requested.From.Add(time.Minute), requested.To}
	reportQuery := url.Values{"appliedRevision": {"2"}, "bufferFrom": {buffer.From.Format(time.RFC3339)}, "bufferTo": {buffer.To.Format(time.RFC3339)}}
	var control controlResponse
	readResponse(t, call(t, server, "GET", app+"/control?"+reportQuery.Encode(), appKey, nil, 200), &control)
	if control.Mode != active || len(control.Commands) != 1 || control.Commands[0].Status != uploading {
		t.Fatalf("unexpected control: %+v", control)
	}
	var detail commandDetail
	readResponse(t, call(t, server, "GET", "/v1/admin/commands/"+command.ID, operatorKey, nil, 200), &detail)
	if detail.AvailableRange == nil || !detail.AvailableRange.From.Equal(buffer.From) {
		t.Fatalf("missing buffer intersection: %+v", detail)
	}

	point := now.Add(-2 * time.Hour)
	session := sessionInfo{ID: "test-session", Kind: "foreground", StartedAt: point.Add(-time.Minute)}
	first := record{ID: "one", Sequence: 1, DeviceAt: point, InstallationID: installationID, Session: session, Build: build,
		Type: "log", Log: &logData{Level: "INFO", Tag: "Test", Message: "ПРИМЕР 100%"}}
	event := record{ID: "two", Sequence: 2, DeviceAt: point.Add(-time.Minute), InstallationID: installationID, Session: session, Build: build,
		Type: "event", Event: &eventData{Name: "vnn_vidvo_sync_result", SchemaVersion: 1, OperationID: "operation", Fields: json.RawMessage(`{"applied":true}`)}}
	exception := record{ID: "three", Sequence: 3, DeviceAt: point, InstallationID: installationID, Session: session, Build: build,
		Type: "exception", Exception: &exceptionData{Type: "java.lang.IllegalStateException", Thread: "main",
			Stack: "java.lang.IllegalStateException: test\n\tat a.a(SourceFile:1)\n"}}
	post := app + "/commands/" + command.ID + "/batches"
	conflict := event
	conflict.Session.Kind = "background"
	assertCode(t, call(t, server, "POST", post, appKey, batch{"rollback", 3, []record{first, conflict}}, 409), "session_conflict")
	call(t, server, "GET", app+"/batches/rollback/receipt", appKey, nil, 404)
	var initialRecords page[recordView]
	readResponse(t, call(t, server, "GET", admin+"/records", operatorKey, nil, 200), &initialRecords)
	if len(initialRecords.Items) != 0 {
		t.Fatal("failed batch persisted records")
	}
	boundary := first
	boundary.DeviceAt = requested.To
	assertCode(t, call(t, server, "POST", post, appKey, batch{"end", 3, []record{boundary}}, 422), "record_outside_command")
	wrongBinding := first
	wrongBinding.InstallationID = registered["installationId"]
	assertCode(t, call(t, server, "POST", post, appKey, batch{"other-binding", 3, []record{wrongBinding}}, 403), "binding_mismatch")

	payload := batch{"initial", 3, []record{first, event, exception}}
	initial := call(t, server, "POST", post, appKey, payload, 200)
	retry := call(t, server, "POST", post, appKey, payload, 200)
	if !bytes.Equal(initial, retry) {
		t.Fatal("batch retry returned a different receipt")
	}
	call(t, server, "POST", post, appKey, batch{"repeat-record", 3, []record{first}}, 200)
	assertCode(t, call(t, server, "POST", post, appKey, batch{"different-snapshot", 4, []record{first}}, 409), "snapshot_conflict")

	var logs page[recordView]
	readResponse(t, call(t, server, "GET", admin+"/records?limit=1", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "three" || logs.NextOffset == nil || *logs.NextOffset != 1 {
		t.Fatalf("unexpected pagination: %+v", logs)
	}
	readResponse(t, call(t, server, "GET", admin+"/records?type=log&q="+url.QueryEscape("пример 100%"), operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "one" {
		t.Fatalf("unexpected search: %+v", logs)
	}
	readResponse(t, call(t, server, "GET", admin+"/records?type=event&operationId=operation&order=asc", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "two" {
		t.Fatalf("unexpected events: %+v", logs)
	}
	call(t, server, "GET", admin+"/sessions?kind=foreground", operatorKey, nil, 200)
	report := commandResult{Status: "partial", Range: &buffer, Count: 3, Reason: "buffer_evicted"}
	call(t, server, "POST", app+"/commands/"+command.ID+"/result", appKey, report, 200)

	var duringStop struct {
		ID string `json:"commandId"`
	}
	readResponse(t, call(t, server, "POST", admin+"/commands", operatorKey, requestCommand, 201), &duringStop)
	var leaseTest struct {
		ID string `json:"commandId"`
	}
	readResponse(t, call(t, server, "POST", admin+"/commands", operatorKey, requestCommand, 201), &leaseTest)
	t.Run("stop during upload", func(t *testing.T) {
		inFlight := payload
		inFlight.ID = "in-flight"
		body := &pausedBody{io.NopCloser(strings.NewReader(encode(inFlight))), make(chan struct{}), make(chan struct{}), false}
		defer body.release()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", app+"/commands/"+duringStop.ID+"/batches", body)
		req.Header.Set("Authorization", "Bearer "+appKey)
		req.Header.Set("X-User-Id", "glpm-user")
		done := make(chan struct{})
		go func() { server.ServeHTTP(rec, req); close(done) }()
		select {
		case <-body.started:
		case <-time.After(5 * time.Second):
			t.Fatal("upload did not reach request body")
		}
		call(t, server, "PUT", admin+"/policy", operatorKey, map[string]any{"mode": stopped}, 200)
		body.release()
		<-done
		if rec.Code != 403 {
			t.Fatalf("upload after stop: %d %s", rec.Code, rec.Body.String())
		}
		assertCode(t, rec.Body.Bytes(), "collection_disabled")
	})
	call(t, server, "GET", app+"/batches/in-flight/receipt", appKey, nil, 404)
	call(t, server, "POST", post, appKey, payload, 403)
	var stoppedInstallation installation
	readResponse(t, call(t, server, "GET", admin, operatorKey, nil, 200), &stoppedInstallation)
	if stoppedInstallation.Policy.Mode != stopped || stoppedInstallation.AppliedPolicy == nil ||
		stoppedInstallation.AppliedPolicy.Mode != active || stoppedInstallation.AppliedPolicy.Revision != 2 {
		t.Fatalf("unexpected applied policy: %+v", stoppedInstallation)
	}
	if got := call(t, server, "GET", app+"/batches/initial/receipt", appKey, nil, 200); !bytes.Equal(got, initial) {
		t.Fatal("receipt changed after stop")
	}
	call(t, server, "POST", app+"/commands/"+command.ID+"/result", appKey, report, 200)
	call(t, server, "PUT", admin+"/policy", operatorKey, map[string]any{"mode": active, "expiresAt": now.Add(time.Hour)}, 200)
	call(t, server, "POST", app+"/commands/"+leaseTest.ID+"/batches", appKey, payload, 410)
	var upcoming struct {
		ID string `json:"commandId"`
	}
	requestCommand["expiresAt"] = now.Add(time.Minute)
	readResponse(t, call(t, server, "POST", admin+"/commands", operatorKey, requestCommand, 201), &upcoming)
	now = now.Add(2 * time.Minute)
	call(t, server, "POST", app+"/commands/"+upcoming.ID+"/batches", appKey, payload, 410)
	now = now.Add(time.Hour)
	call(t, server, "POST", app+"/commands/"+upcoming.ID+"/batches", appKey, payload, 403)
	call(t, server, "GET", admin+"/audit", operatorKey, nil, 200)

	testLateMapping(t, server, admin, build)
}

func testLateMapping(t *testing.T, server *Server, admin string, build buildMeta) {
	ctx := context.Background()
	if processed, err := server.retraceNext(ctx, Retracer{}); err != nil || !processed {
		t.Fatalf("checking missing mapping: %v, %v", processed, err)
	}
	var logs page[recordView]
	path := admin + "/records?type=exception"
	readResponse(t, call(t, server, "GET", path, operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].RetraceStatus != mappingMiss {
		t.Fatalf("unexpected mapping status: %+v", logs)
	}
	mapping := "example.ReleaseCrash -> a:\n    1:1:void fail():42:42 -> a\n"
	otherBuild := build
	otherBuild.BuildID = "release-other"
	uploadMapping(t, server, otherBuild, strings.ReplaceAll(mapping, "ReleaseCrash", "WrongCrash"), ciKey, 200)
	uploadMapping(t, server, build, mapping, operatorKey, 401)
	uploadMapping(t, server, build, mapping, ciKey, 200)
	uploadMapping(t, server, build, mapping, ciKey, 200)
	uploadMapping(t, server, build, strings.ReplaceAll(mapping, "ReleaseCrash", "WrongCrash"), ciKey, 409)
	var builds page[buildView]
	readResponse(t, call(t, server, "GET", "/v1/admin/builds?versionCode=142", operatorKey, nil, 200), &builds)
	if len(builds.Items) != 2 || builds.Items[0].WaitingStacks+builds.Items[1].WaitingStacks != 1 {
		t.Fatalf("unexpected build stats: %+v", builds)
	}
	jar := os.Getenv("TEST_RETRACE_JAR")
	if jar == "" {
		return
	}
	if processed, err := server.retraceNext(ctx, Retracer{Java: "java", Jar: jar}); err != nil || !processed {
		t.Fatalf("retrace worker: %v, %v", processed, err)
	}
	readResponse(t, call(t, server, "GET", path, operatorKey, nil, 200), &logs)
	r := logs.Items[0]
	if r.RetraceStatus != deobfuscated || r.RestoredStack == nil || !strings.Contains(*r.RestoredStack, "example.ReleaseCrash.fail") ||
		strings.Contains(*r.RestoredStack, "WrongCrash") || !strings.Contains(r.Exception.Stack, "a.a") {
		t.Fatalf("unexpected retrace result: %+v", r)
	}
}

type pausedBody struct {
	io.ReadCloser
	started, released chan struct{}
	startedReading    bool
}

func (b *pausedBody) Read(out []byte) (int, error) {
	if !b.startedReading {
		b.startedReading = true
		close(b.started)
		<-b.released
	}
	return b.ReadCloser.Read(out)
}

func (b *pausedBody) release() {
	select {
	case <-b.released:
	default:
		close(b.released)
	}
}

func appToken(key []byte, subject string, now time.Time) string {
	return deviceToken(key, subject, "test-device", now)
}

func deviceToken(key []byte, subject, deviceID string, now time.Time) string {
	base64 := base64.RawURLEncoding
	header := base64.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	claims := base64.EncodeToString([]byte(encode(map[string]any{
		"iss": "test-glpm", "aud": "glpm-diagnostics", "device_id": deviceID, "sub": subject,
		"exp": now.Add(24 * time.Hour).Unix(),
	})))
	signed := header + "." + claims
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signed))
	return signed + "." + base64.EncodeToString(mac.Sum(nil))
}

func call(t *testing.T, server http.Handler, method, path, key string, payload any, status int) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(encode(payload)))
	req.Header.Set("Authorization", "Bearer "+key)
	segments := strings.Split(key, ".")
	if strings.HasPrefix(path, "/v1/installations") && len(segments) == 3 {
		var claims struct {
			Subject string `json:"sub"`
		}
		if data, err := base64.RawURLEncoding.DecodeString(segments[1]); err == nil {
			if json.Unmarshal(data, &claims) == nil {
				req.Header.Set("X-User-Id", claims.Subject)
			}
		}
	}
	return execute(t, server, req, status)
}

func uploadMapping(t *testing.T, server http.Handler, build buildMeta, mapping, key string, status int) {
	t.Helper()
	uploadMappingAt(t, server, "/v1/builds/"+build.BuildID+"/mapping", build, mapping, key, status)
}

func uploadMappingAt(t *testing.T, server http.Handler, path string, build buildMeta, mapping, key string, status int) {
	t.Helper()
	req := httptest.NewRequest("PUT", path, strings.NewReader(mapping))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-Application-Id", build.ApplicationID)
	req.Header.Set("X-Build-Variant", build.Variant)
	req.Header.Set("X-Version-Code", strconv.FormatInt(build.VersionCode, 10))
	req.Header.Set("X-Version-Name", build.VersionName)
	req.Header.Set("X-Mapping-Sha256", fingerprint([]byte(mapping)))
	execute(t, server, req, status)
}

func execute(t *testing.T, server http.Handler, req *http.Request, status int) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s %s: got %d, want %d: %s", req.Method, req.URL, rec.Code, status, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func readResponse(t *testing.T, body []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("invalid response: %s: %v", body, err)
	}
}

func assertCode(t *testing.T, body []byte, code string) {
	t.Helper()
	var response apiError
	readResponse(t, body, &response)
	if response.Code != code {
		t.Fatalf("got %s, want %s", response.Code, code)
	}
}
