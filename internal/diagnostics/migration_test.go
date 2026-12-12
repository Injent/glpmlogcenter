package diagnostics

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrackingMigration(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testTrackingMigration(t, "") })
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		t.Run("postgres", func(t *testing.T) { testTrackingMigration(t, testSchema(t, dsn)) })
	}
}

func testTrackingMigration(t *testing.T, dsn string) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migration.db")
	open := func() *Store {
		store, err := OpenStore(ctx, dsn, path)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open()
	defer func() { store.Close() }()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := store.read().exec(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Restore the old global user constraint and device schema.
	exec("DROP INDEX project_devices")
	exec("ALTER TABLE installations DROP COLUMN project_id")
	exec("DROP TABLE tracking_installations")
	exec("DROP TABLE tracking_upload_settings")
	exec("DROP TABLE tracked_users")
	exec(`CREATE TABLE tracked_users(id TEXT PRIMARY KEY,user_id TEXT NOT NULL UNIQUE,
        generation BIGINT NOT NULL,started_at BIGINT NOT NULL,expires_at BIGINT NOT NULL,
        stopped_at BIGINT,actor TEXT NOT NULL,stopped_by TEXT)`)
	if err := createTables(ctx, store.read()); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO tracked_users VALUES ('original','shared',2,1,0,NULL,'operator',NULL)")
	exec("INSERT INTO tracking_upload_settings VALUES ('original',5,73)")
	projects := []string{id(), id()}
	for _, project := range projects {
		app := project + "/app"
		exec("INSERT INTO projects VALUES (?,?,'',1)", project, project)
		exec("INSERT INTO builds(application_id,build_id,variant,version_code,version_name,created_at) VALUES (?,'b','release',1,'v',1)", app)
		exec(`INSERT INTO installations(id,user_id,device_id,application_id,build_id,device,last_contact,mode,revision,level,buffer_bytes,retention_seconds)
            VALUES (?,'shared','phone',?,'b','{}',1,'ACTIVE',3,'INFO',1,1)`, project, app)
		exec("INSERT INTO tracking_installations(tracking_id,installation_id,generation,managed_revision) VALUES ('original',?,2,3)", project)
	}
	for range 2 {
		store.Close()
		store = open()
		for _, project := range projects {
			card, err := trackingByUser(ctx, store.read(), project, "shared", time.Now())
			if err != nil || card.IntervalSeconds != 73 || card.generation != 2 {
				t.Fatalf("missing settings: %+v %v", card, err)
			}
			links, err := trackedLinks(ctx, store.read(), card)
			if err != nil || len(links) != 1 || links[project].Int64 != 3 {
				t.Fatalf("wrong device links: %+v %v", links, err)
			}
		}
	}
}
