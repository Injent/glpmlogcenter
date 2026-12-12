package diagnostics

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMappingEncoding(t *testing.T) {
	plain := []byte("example.Demo -> a:\n")
	packed, err := compressMapping(plain)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		encoding string
		data     []byte
		status   int
	}{
		{"gzip", packed, 200}, {"identity", plain, 200}, {"br", packed, 415},
		{"gzip", packed[:len(packed)-1], 400}, {"gzip", plain, 400}, {"gzip", append(packed, 1), 400},
		{"", packed, 422},
	} {
		req := httptest.NewRequest("PUT", "/", bytes.NewReader(tc.data))
		req.Header.Set("Content-Encoding", tc.encoding)
		data, err := readMapping(httptest.NewRecorder(), req, fingerprint(plain))
		if tc.status != 200 {
			var problem *apiError
			if !errors.As(err, &problem) || problem.Status != tc.status {
				t.Fatalf("expected %d, got %v", tc.status, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if _, err := expandMapping(&out, data, int64(len(plain))); err != nil || !bytes.Equal(plain, out.Bytes()) {
			t.Fatalf("round trip: %v", err)
		}
	}
	var problem *apiError
	if _, err := expandMapping(io.Discard, packed, int64(len(plain)-1)); !errors.As(err, &problem) || problem.Status != 413 {
		t.Fatalf("expected size rejection, got %v", err)
	}
}

func TestMappingRetention(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testMappingRetention(t, "") })
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		t.Run("postgres", func(t *testing.T) { testMappingRetention(t, testSchema(t, dsn)) })
	}
}

func testMappingRetention(t *testing.T, dsn string) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mappings.db")
	open := func() *Store {
		store, err := OpenStore(ctx, dsn, path)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open()
	defer func() { store.Close() }()
	scope := projectBuildPrefix(id())
	other := projectBuildPrefix(id())
	insert := func(app string, n int, value string) {
		t.Helper()
		_, err := store.read().exec(ctx, `INSERT INTO builds(application_id,build_id,variant,version_code,version_name,created_at,mapping_sha,mapping_at,mapping)
            VALUES (?,?,'release',1,'v',1,?,?,?)`, app, fmt.Sprint(n), fingerprint([]byte(value)), n, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
	}
	for n, value := range []string{"evicted", "second", "shared", "shared", "fifth", "sixth"} {
		insert(scope+fmt.Sprint(n%2), n, value)
	}
	insert(other+"app", 0, "evicted")
	for range 2 {
		store.Close()
		store = open()
		var active, blobs, raw, all int
		if err := store.read().row(ctx, `SELECT COUNT(mapping_at),COUNT(mapping),COUNT(*) FROM builds`).Scan(&active, &raw, &all); err != nil {
			t.Fatal(err)
		}
		if err := store.read().row(ctx, "SELECT COUNT(*) FROM mapping_blobs WHERE scope=?", scope).Scan(&blobs); err != nil {
			t.Fatal(err)
		}
		if active != 6 || blobs != 4 || raw != 0 || all != 7 {
			t.Fatalf("active=%d blobs=%d raw=%d total=%d", active, blobs, raw, all)
		}
		var data []byte
		if err := store.read().row(ctx, "SELECT m.content FROM builds b"+mappingJoin+" WHERE b.application_id=? AND b.build_id='0'", scope+"0").Scan(&data); err != nil || data != nil {
			t.Fatalf("old mapping not evicted: %v", err)
		}
		if err := store.read().row(ctx, "SELECT m.content FROM builds b"+mappingJoin+" WHERE b.application_id=?", other+"app").Scan(&data); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if _, err := expandMapping(&out, data, maxMappingSize); err != nil || out.String() != "evicted" {
			t.Fatal("other project lost its mapping")
		}
	}
	server, err := NewServer(store, Config{AppIssuer: "test", AppSigningKey: []byte("test-app-signing-key-with-32-bytes"), OperatorKeys: map[string]string{"operator": operatorKey}, CIKeys: map[string]string{"ci": ciKey}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 6; i++ {
		build := buildMeta{"example.app", fmt.Sprint(i), "release", int64(i), "v"}
		uploadMapping(t, server, build, fmt.Sprint(i), ciKey, 200)
	}
	var count int
	if err := store.read().row(ctx, "SELECT COUNT(*) FROM mapping_blobs WHERE scope='example.app'").Scan(&count); err != nil || count != 5 {
		t.Fatalf("retention on upload: %d %v", count, err)
	}
}
