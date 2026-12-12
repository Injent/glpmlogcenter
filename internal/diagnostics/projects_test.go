package diagnostics

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectLogs(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testProjectLogs(t, "") })
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		t.Run("postgres", func(t *testing.T) { testProjectLogs(t, testSchema(t, dsn)) })
	}
}

func testProjectLogs(t *testing.T, dsn string) {
	store, err := OpenStore(context.Background(), dsn, filepath.Join(t.TempDir(), "projects.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	server, err := NewServer(store, Config{
		AppIssuer: "test-glpm", AppSigningKey: []byte("test-app-signing-key-with-32-bytes"),
		OperatorKeys: map[string]string{"operator": operatorKey}, CIKeys: map[string]string{"ci": ciKey},
	})
	if err != nil {
		t.Fatal(err)
	}

	const base = "/v1/admin/projects"
	create := func(name string) map[string]string {
		t.Helper()
		var p map[string]string
		readResponse(t, call(t, server, "POST", base, operatorKey, map[string]string{"name": name}, 201), &p)
		if p["id"] == "" || p["key"] == "" {
			t.Fatal("missing project ID or ingestion key")
		}
		return p
	}
	phone, tablet := create("Телефон"), create("Планшет")
	phoneAdmin := base + "/" + phone["id"]
	tabletAdmin := base + "/" + tablet["id"]
	var phoneKeys, tabletKeys projectKeys
	readResponse(t, call(t, server, "GET", phoneAdmin+"/keys", operatorKey, nil, 200), &phoneKeys)
	readResponse(t, call(t, server, "GET", tabletAdmin+"/keys", operatorKey, nil, 200), &tabletKeys)
	if phoneKeys.Logs != phone["key"] || phoneKeys.Logs == phoneKeys.Mapping || phoneKeys.Mapping == "" ||
		tabletKeys.Mapping == "" || tabletKeys.Mapping == phoneKeys.Mapping {
		t.Fatal("expected independently scoped, copyable keys")
	}
	call(t, server, "GET", phoneAdmin+"/keys", phoneKeys.Logs, nil, 401)
	call(t, server, "POST", base, operatorKey, map[string]string{"name": " Телефон "}, 409)
	var projects page[map[string]string]
	readResponse(t, call(t, server, "GET", base, operatorKey, nil, 200), &projects)
	if len(projects.Items) != 2 || projects.Items[0]["key"] != "" || projects.Items[1]["key"] != "" {
		t.Fatal("project listing missing entries or exposing ingestion key")
	}

	phoneURL := "/v1/projects/" + phone["id"] + "/logs"
	tabletURL := "/v1/projects/" + tablet["id"] + "/logs"
	body := map[string]any{"id": "entry", "level": "info", "message": "Готово_100%", "fields": map[string]any{"count": 1, "userId": "demo-1"}}
	call(t, server, "POST", tabletURL, phone["key"], body, 401)
	call(t, server, "GET", base+"/"+phone["id"]+"/logs", phone["key"], nil, 401)

	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)
	streamPath := "/v1/admin/log-stream?projectId=" + phone["id"]
	call(t, server, "GET", streamPath, phone["key"], nil, 401)
	stream := openTestStream(t, httpServer.URL+streamPath, "logs")
	first := call(t, server, "POST", phoneURL, phone["key"], body, 201)
	assertStreamUpdate(t, stream, "logs")
	retry := call(t, server, "POST", phoneURL, phone["key"], body, 200)
	if string(first) != string(retry) {
		t.Fatal("retry changed the receipt")
	}
	body["message"] = "Другой лог"
	call(t, server, "POST", tabletURL, tablet["key"], body, 201)
	body["message"] = "Повтор с изменённым содержимым"
	call(t, server, "POST", tabletURL, tablet["key"], body, 409)

	var logs page[projectLog]
	readResponse(t, call(t, server, "GET", base+"/"+phone["id"]+"/logs?level=INFO&q=%D0%9E%D0%92%D0%9E_100%25", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "entry" || logs.Items[0].Tag != "" {
		t.Fatalf("unexpected filtered logs: %+v", logs)
	}
	readResponse(t, call(t, server, "GET", phoneAdmin+"/logs?userId=demo-1", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "entry" {
		t.Fatalf("unexpected logs for user: %+v", logs)
	}
	readResponse(t, call(t, server, "GET", phoneAdmin+"/logs?userId=demo", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 0 {
		t.Fatal("project log user ID filter should be exact")
	}
	readResponse(t, call(t, server, "GET", base+"/"+tablet["id"]+"/logs", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].Message != "Другой лог" {
		t.Fatalf("unexpected logs in second project: %+v", logs)
	}

	var rotated projectKey
	readResponse(t, call(t, server, "POST", base+"/"+phone["id"]+"/key", operatorKey, nil, 200), &rotated)
	delete(body, "id")
	call(t, server, "POST", phoneURL, phone["key"], body, 401)
	call(t, server, "POST", phoneURL, rotated.Key, body, 201)
	assertStreamUpdate(t, stream, "logs")

	build := buildMeta{"ru.example", "project-build", "release", 1, "1.0"}
	mapping := "example.Widget -> a:\n"
	tabletMapping := "example.Tablet -> a:\n"
	mappingPath := func(projectID string) string {
		return "/v1/projects/" + projectID + "/builds/" + build.BuildID + "/mapping"
	}
	uploadMappingAt(t, server, mappingPath(phone["id"]), build, mapping, rotated.Key, 401)
	uploadMappingAt(t, server, mappingPath(phone["id"]), build, mapping, tabletKeys.Mapping, 401)
	uploadMappingAt(t, server, mappingPath(tablet["id"]), build, tabletMapping, tabletKeys.Mapping, 200)
	uploadMappingAt(t, server, mappingPath(phone["id"]), build, mapping, phoneKeys.Mapping, 200)

	call(t, server, "POST", phoneURL, rotated.Key, map[string]any{
		"id": "stack", "level": "ERROR", "message": "Сбой", "build": build, "stack": "java.lang.Exception\n\tat a.b(SourceFile:1)",
	}, 201)
	assertStreamUpdate(t, stream, "logs")
	var projectBuilds page[buildView]
	readResponse(t, call(t, server, "GET", "/v1/admin/builds?projectId="+phone["id"], operatorKey, nil, 200), &projectBuilds)
	if len(projectBuilds.Items) != 1 || projectBuilds.Items[0].ApplicationID != build.ApplicationID ||
		projectBuilds.Items[0].WaitingStacks != 1 {
		t.Fatalf("unexpected builds for project: %+v", projectBuilds)
	}
	phone["key"] = rotated.Key
	testProjectDevices(t, server, phone, tablet, build)
	call(t, server, "DELETE", phoneAdmin, operatorKey, map[string]string{"name": "телефон"}, 422)
	call(t, server, "GET", phoneAdmin+"/keys", operatorKey, nil, 200)
	call(t, server, "DELETE", phoneAdmin, phoneKeys.Mapping, nil, 401)
	call(t, server, "DELETE", phoneAdmin, operatorKey, map[string]string{"name": "Телефон"}, 204)
	call(t, server, "GET", phoneAdmin+"/keys", operatorKey, nil, 404)
	var cards page[trackingView]
	readResponse(t, call(t, server, "GET", tabletAdmin+"/tracking", operatorKey, nil, 200), &cards)
	if len(cards.Items) != 1 || cards.Items[0].Status != "tracking" || cards.Items[0].InstallationCount != 1 || cards.Items[0].RecordCount != 0 {
		t.Fatal("second project tracking affected")
	}
	call(t, server, "POST", phoneURL, rotated.Key, body, 401)
	uploadMappingAt(t, server, mappingPath(phone["id"]), build, mapping, phoneKeys.Mapping, 401)
	uploadMappingAt(t, server, mappingPath(tablet["id"]), build, tabletMapping, tabletKeys.Mapping, 200)
	readResponse(t, call(t, server, "GET", tabletAdmin+"/logs", operatorKey, nil, 200), &logs)
	if len(logs.Items) != 1 || logs.Items[0].ID != "entry" {
		t.Fatal("deleting one project affected another")
	}
}

func openTestStream(t *testing.T, url, event string) *bufio.Reader {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+operatorKey)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatalf("unexpected stream response: %s (%s)", response.Status, response.Header.Get("Content-Type"))
	}
	stream := bufio.NewReader(response.Body)
	assertStreamUpdate(t, stream, event)
	return stream
}

func assertStreamUpdate(t *testing.T, stream *bufio.Reader, event string) {
	t.Helper()
	for _, expected := range []string{"event: " + event + "\n", "data: changed\n", "\n"} {
		line, err := stream.ReadString('\n')
		if err != nil || line != expected {
			t.Fatalf("expected %q, got %q (%v)", expected, line, err)
		}
	}
}

func testProjectDevices(t *testing.T, server *Server, first, second map[string]string, build buildMeta) {
	t.Helper()
	app := func(project map[string]string, method, path string, body any, code int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/installations"+path, strings.NewReader(encode(body)))
		req.Header.Set("Authorization", "Bearer "+project["key"])
		req.Header.Set("X-Project-Id", project["id"])
		req.Header.Set("X-Device-Id", "same-device")
		req.Header.Set("X-User-Id-Encoded", "same-user")
		return execute(t, server, req, code)
	}
	register := func(project map[string]string) string {
		var result map[string]string
		readResponse(t, app(project, "POST", "", map[string]any{"device": map[string]string{"model": "test"}, "build": build}, 201), &result)
		return result["installationId"]
	}
	a, b := register(first), register(second)
	base := "/v1/admin/projects/"
	left, right := base+first["id"], base+second["id"]
	settings := uploadSettings{UploadFrom: time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond), IntervalSeconds: 7}
	payload := map[string]any{"userId": "same-user", "policy": settings}
	var card trackingView
	readResponse(t, call(t, server, "POST", left+"/tracking", operatorKey, payload, 201), &card)
	if card.uploadSettings != settings {
		t.Fatalf("new tracking settings lost: %+v", card.uploadSettings)
	}
	if card.InstallationCount != 1 {
		t.Fatal("shared installations")
	}
	var policy policy
	readResponse(t, app(second, "GET", "/"+b+"/control", nil, 200), &policy)
	if policy.Mode == active {
		t.Fatal("tracking enabled in wrong project")
	}
	readResponse(t, app(first, "GET", "/"+a+"/control", nil, 200), &policy)
	if policy.Mode != active {
		t.Fatal("tracking not enabled")
	}
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)
	stream := openTestStream(t, httpServer.URL+left+"/log-stream?trackingId="+card.ID, "logs")
	now := time.Now().UTC()
	entry := record{ID: "one", Sequence: 1, DeviceAt: now, InstallationID: a, Build: build,
		Session: sessionInfo{ID: "session", Kind: "foreground", StartedAt: now.Add(-time.Minute)},
		Type:    "log", Log: &logData{Level: "INFO", Tag: "Test", Message: "test"}}
	app(first, "POST", "/"+a+"/uploads", map[string]any{"revision": policy.Revision, "device": map[string]string{"model": "test"}, "batch": batch{"upload", 1, []record{entry}}}, 200)
	assertStreamUpdate(t, stream, "logs")
	for _, prefix := range []string{right, "/v1/admin"} {
		for _, path := range []string{"/tracking/" + card.ID, "/installations/" + a + "/records", "/log-stream?trackingId=" + card.ID} {
			call(t, server, "GET", prefix+path, operatorKey, nil, 404)
		}
		call(t, server, "POST", prefix+"/tracking/"+card.ID+"/stop", operatorKey, nil, 404)
	}
	var other trackingView
	readResponse(t, call(t, server, "POST", right+"/tracking", operatorKey, payload, 201), &other)
	if other.ID == card.ID || other.RecordCount != 0 {
		t.Fatal("shared tracking")
	}
	app(second, "GET", "/"+b+"/control", nil, 200)
	call(t, server, "POST", left+"/tracking/"+card.ID+"/stop", operatorKey, nil, 200)
	readResponse(t, app(second, "GET", "/"+b+"/control", nil, 200), &policy)
	if policy.Mode != active {
		t.Fatal("tracking stopped in wrong project")
	}
}
