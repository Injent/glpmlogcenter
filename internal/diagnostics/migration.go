package diagnostics

import "context"

// Runs under the schema transaction and lock. SQLite cannot drop the old
// UNIQUE(user_id) constraint in place, so rebuild the three related tables.
func migrateTracking(ctx context.Context, q querySet) error {
	check := "SELECT EXISTS (SELECT 1 FROM pragma_table_info('tracked_users') WHERE name='project_id')"
	if q.postgres {
		check = "SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='tracked_users' AND column_name='project_id')"
	}
	var migrated bool
	if err := q.row(ctx, check).Scan(&migrated); err != nil {
		return err
	}
	if !migrated {
		if err := splitTracking(ctx, q); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		"CREATE UNIQUE INDEX IF NOT EXISTS tracking_user_scope ON tracked_users((COALESCE(project_id,'')),user_id)",
		"CREATE INDEX IF NOT EXISTS project_tracking_start ON tracked_users((COALESCE(project_id,'')),started_at DESC,id)",
		"CREATE INDEX IF NOT EXISTS project_devices ON installations((COALESCE(project_id,'')),user_id,last_contact DESC)",
	} {
		if _, err := q.exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func splitTracking(ctx context.Context, q querySet) error {
	for _, stmt := range []string{
		"ALTER TABLE installations ADD COLUMN project_id TEXT REFERENCES projects(id)",
		"UPDATE installations SET project_id=substr(application_id,1,32) WHERE substr(application_id,33,1)='/'",
		"CREATE TEMP TABLE old_tracking AS SELECT * FROM tracked_users",
		"CREATE INDEX old_tracking_id ON old_tracking(id)",
		"CREATE TEMP TABLE old_links AS SELECT * FROM tracking_installations",
		"CREATE TEMP TABLE old_settings AS SELECT * FROM tracking_upload_settings",
		"DROP TABLE tracking_installations",
		"DROP TABLE tracking_upload_settings",
		"DROP TABLE tracked_users",
	} {
		if _, err := q.exec(ctx, stmt); err != nil {
			return err
		}
	}
	if err := createTables(ctx, q); err != nil {
		return err
	}
	// Preserve each user's existing device scopes. A pending card without
	// devices can only be assigned unambiguously when there is one project.
	rows, err := q.rows(ctx, `SELECT DISTINCT t.id, CASE WHEN i.id IS NULL THEN
        (SELECT MIN(id) FROM projects HAVING COUNT(*)=1) ELSE i.project_id END AS scope
        FROM old_tracking t LEFT JOIN installations i ON i.user_id=t.user_id ORDER BY t.id,scope`)
	if err != nil {
		return err
	}
	type assignment struct {
		old     string
		project *string
	}
	var assignments []assignment
	for rows.Next() {
		var a assignment
		if err := rows.Scan(&a.old, &a.project); err != nil {
			rows.Close()
			return err
		}
		assignments = append(assignments, a)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	previous := ""
	for _, a := range assignments {
		next := a.old
		if previous == a.old {
			next = id()
		}
		previous = a.old
		if _, err := q.exec(ctx, `INSERT INTO tracked_users(id,project_id,user_id,generation,started_at,expires_at,stopped_at,actor,stopped_by)
            SELECT ?,?,user_id,generation,started_at,expires_at,stopped_at,actor,stopped_by FROM old_tracking WHERE id=?`, next, a.project, a.old); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`INSERT INTO tracking_upload_settings(tracking_id,upload_from,interval_seconds)
         SELECT t.id,s.upload_from,s.interval_seconds FROM old_settings s JOIN old_tracking o ON o.id=s.tracking_id
         JOIN tracked_users t ON t.user_id=o.user_id`,
		`INSERT INTO tracking_installations(tracking_id,installation_id,generation,managed_revision,command_id,last_issued_at,suppressed)
         SELECT t.id,l.installation_id,l.generation,l.managed_revision,l.command_id,l.last_issued_at,l.suppressed
         FROM old_links l JOIN installations i ON i.id=l.installation_id JOIN tracked_users t
         ON t.user_id=i.user_id AND COALESCE(t.project_id,'')=COALESCE(i.project_id,'')`,
		"DROP TABLE old_settings", "DROP TABLE old_links", "DROP TABLE old_tracking",
	} {
		if _, err := q.exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
