package diagnostics

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testTracking(t *testing.T, dsn string) {
	now := time.Date(2026, 1, 21, 12, 0, 0, 0, time.UTC)
	store, err := OpenStore(context.Background(), dsn, filepath.Join(t.TempDir(), "tracking.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := []byte("test-app-signing-key-with-32-bytes")
	server, err := NewServer(store, Config{
		AppIssuer: "test-glpm", AppSigningKey: key,
		OperatorKeys: map[string]string{"operator": operatorKey}, CIKeys: map[string]string{"ci": ciKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.now = func() time.Time { return now }
	appKey := deviceToken(key, "future-user", "phone", now)
	secondKey := deviceToken(key, "future-user", "tablet", now)
	thirdKey := deviceToken(key, "future-user", "offline", now)
	otherKey := appToken(key, "other-user", now)

	path := "/v1/admin/tracking"
	payload := map[string]string{"userId": "future-user"}
	var tracked trackingView
	readResponse(t, call(t, server, "POST", path, operatorKey, payload, 201), &tracked)
	if tracked.InstallationCount != 0 || tracked.LastContact != nil || tracked.Status != "tracking" ||
		!tracked.ExpiresAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("unexpected empty card: %+v", tracked)
	}
	group := path + "/" + tracked.ID
	var devices page[installation]
	readResponse(t, call(t, server, "GET", group+"/installations", operatorKey, nil, 200), &devices)
	if len(devices.Items) != 0 {
		t.Fatal("card already shows devices")
	}
	call(t, server, "POST", path, operatorKey, payload, 200)

	build := buildMeta{"ru.rcfh.aas", "release-track", "standaloneRelease", 142, "1.42"}
	request := map[string]any{"build": build, "device": map[string]any{"model": "Test"}}
	req := httptest.NewRequest("POST", "/v1/installations", strings.NewReader(encode(request)))
	req.Header.Set("Authorization", "Bearer "+otherKey)
	assertCode(t, execute(t, server, req, 403), "user_header_mismatch")
	req = httptest.NewRequest("POST", "/v1/installations", strings.NewReader(encode(request)))
	req.Header.Set("Authorization", "Bearer "+otherKey)
	req.Header.Set("X-User-Id", "future-user")
	assertCode(t, execute(t, server, req, 403), "user_header_mismatch")

	reg := func(token string) string {
		t.Helper()
		var result map[string]string
		readResponse(t, call(t, server, "POST", "/v1/installations", token, request, 201), &result)
		return result["installationId"]
	}
	phone, tablet, offline := reg(appKey), reg(secondKey), reg(thirdKey)
	other := reg(otherKey)
	control := func(id, key string) controlResponse {
		t.Helper()
		var result controlResponse
		readResponse(t, call(t, server, "GET", "/v1/installations/"+id+"/control", key, nil, 200), &result)
		return result
	}
	if unrelated := control(other, otherKey); unrelated.Mode != localOnly || len(unrelated.Commands) > 0 {
		t.Fatalf("tracking affected another account: %+v", unrelated)
	}
	manualPath := "/v1/admin/installations/" + tablet + "/policy"
	call(t, server, "PUT", manualPath, operatorKey, map[string]any{"mode": localOnly}, 200)
	if overridden := control(tablet, secondKey); overridden.Mode != localOnly || len(overridden.Commands) > 0 {
		t.Fatalf("explicit policy override ignored: %+v", overridden)
	}

	current := control(phone, appKey)
	if current.Mode != active || len(current.Commands) != 1 || current.Commands[0].Source != "tracking" ||
		!current.Commands[0].Range.From.Equal(now.Add(-24*time.Hour)) {
		t.Fatalf("automatic command missing: %+v", current)
	}
	c := current.Commands[0]
	stamp := now.Add(-time.Hour)
	r := record{ID: "entry", Sequence: 1, InstallationID: phone, Build: build, DeviceAt: stamp,
		Session: sessionInfo{ID: "s1", Kind: "foreground", StartedAt: stamp},
		Type:    "log", Log: &logData{Level: "INFO", Tag: "App", Message: "Retrospective log"}}
	phonePath := "/v1/installations/" + phone
	call(t, server, "POST", phonePath+"/commands/"+c.ID+"/batches", appKey, batch{"tracking-batch", 1, []record{r}}, 200)
	call(t, server, "POST", phonePath+"/commands/"+c.ID+"/result", appKey, commandResult{Status: "complete", Range: &c.Range, Count: 1}, 200)
	if next := control(phone, appKey); len(next.Commands) > 0 {
		t.Fatalf("rapid control issued another command: %+v", next)
	}
	now = now.Add(6 * time.Minute)
	next := control(phone, appKey)
	if len(next.Commands) != 1 || next.Commands[0].ID == c.ID || !next.Commands[0].Range.To.Equal(now) {
		t.Fatalf("next automatic command missing: %+v", next)
	}
	readResponse(t, call(t, server, "GET", group, operatorKey, nil, 200), &tracked)
	if tracked.InstallationCount != 3 || tracked.RecordCount != 1 || tracked.LastContact == nil {
		t.Fatalf("card did not update: %+v", tracked)
	}
	var records page[recordView]
	readResponse(t, call(t, server, "GET", group+"/records", operatorKey, nil, 200), &records)
	if len(records.Items) != 1 || records.Items[0].InstallationID != phone || records.Items[0].ID != r.ID {
		t.Fatalf("missing aggregated logs: %+v", records)
	}
	call(t, server, "POST", group+"/stop", operatorKey, nil, 200)
	assertCode(t, call(t, server, "POST", phonePath+"/commands/"+next.Commands[0].ID+"/batches", appKey,
		batch{"after-stop", 1, []record{r}}, 403), "collection_disabled")
	call(t, server, "GET", phonePath+"/batches/tracking-batch/receipt", appKey, nil, 200)
	if checkedAfterStop := control(offline, thirdKey); checkedAfterStop.Mode != localOnly || len(checkedAfterStop.Commands) != 0 {
		t.Fatalf("stopped tracking affected an offline device: %+v", checkedAfterStop)
	}
	call(t, server, "POST", path, operatorKey, payload, 200)
	if restarted := control(tablet, secondKey); restarted.Mode != active || len(restarted.Commands) != 1 {
		t.Fatalf("restart did not create a new tracking run: %+v", restarted)
	}
}
