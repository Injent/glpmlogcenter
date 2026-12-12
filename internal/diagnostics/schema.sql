CREATE TABLE IF NOT EXISTS operator_sessions (
    token_hash TEXT PRIMARY KEY,
    operator_name TEXT NOT NULL,
    operator_key_hash TEXT NOT NULL,
    expires_at BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS operator_sessions_by_expiration ON operator_sessions (expires_at);

CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    ingest_key_hash TEXT NOT NULL,
    created_at BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS project_logs (
    project_id TEXT NOT NULL REFERENCES projects(id),
    id TEXT NOT NULL,
    occurred_at BIGINT NOT NULL,
    received_at BIGINT NOT NULL,
    level TEXT NOT NULL,
    message TEXT NOT NULL,
    message_folded TEXT NOT NULL,
    tag TEXT NOT NULL,
    fields TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    PRIMARY KEY (project_id, id)
);

CREATE TABLE IF NOT EXISTS project_access_keys (
    project_id TEXT NOT NULL REFERENCES projects(id),
    kind TEXT NOT NULL,
    secret TEXT NOT NULL,
    key_hash TEXT NOT NULL,
    PRIMARY KEY (project_id, kind)
);

CREATE INDEX IF NOT EXISTS project_logs_by_time ON project_logs (project_id, received_at DESC, id);

CREATE TABLE IF NOT EXISTS builds (
    application_id TEXT NOT NULL,
    build_id TEXT NOT NULL,
    variant TEXT NOT NULL,
    version_code BIGINT NOT NULL,
    version_name TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    mapping_sha TEXT,
    mapping BLOB,
    mapping_at BIGINT,
    PRIMARY KEY (application_id, build_id)
);

CREATE TABLE IF NOT EXISTS project_log_stacks (
    project_id TEXT NOT NULL,
    log_id TEXT NOT NULL,
    application_id TEXT NOT NULL,
    build_id TEXT NOT NULL,
    original_stack TEXT NOT NULL,
    restored_stack TEXT,
    retrace_status TEXT NOT NULL,
    PRIMARY KEY (project_id, log_id),
    FOREIGN KEY (project_id, log_id) REFERENCES project_logs(project_id, id),
    FOREIGN KEY (application_id, build_id) REFERENCES builds(application_id, build_id)
);

CREATE INDEX IF NOT EXISTS project_stacks_by_status ON project_log_stacks (retrace_status);

CREATE TABLE IF NOT EXISTS installations (
    id TEXT PRIMARY KEY,
    project_id TEXT REFERENCES projects(id),
    user_id TEXT NOT NULL,
    device_id TEXT NOT NULL,
    application_id TEXT NOT NULL,
    build_id TEXT NOT NULL,
    device TEXT NOT NULL,
    last_contact BIGINT NOT NULL,
    mode TEXT NOT NULL,
    revision BIGINT NOT NULL,
    policy_expires BIGINT,
    level TEXT NOT NULL,
    buffer_bytes BIGINT NOT NULL,
    retention_seconds BIGINT NOT NULL,
    applied_revision BIGINT NOT NULL DEFAULT 0,
    applied_at BIGINT,
    buffer_from BIGINT,
    buffer_to BIGINT,
    buffer_reported_at BIGINT,
    UNIQUE (user_id, device_id, application_id),
    FOREIGN KEY (application_id, build_id) REFERENCES builds(application_id, build_id)
);

CREATE TABLE IF NOT EXISTS policies (
    installation_id TEXT NOT NULL REFERENCES installations(id),
    revision BIGINT NOT NULL,
    content TEXT NOT NULL,
    PRIMARY KEY (installation_id, revision)
);

CREATE TABLE IF NOT EXISTS commands (
    id TEXT PRIMARY KEY,
    installation_id TEXT NOT NULL REFERENCES installations(id),
    from_at BIGINT NOT NULL,
    to_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    types TEXT NOT NULL,
    status TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    result TEXT,
    upper_sequence BIGINT,
    source TEXT NOT NULL DEFAULT 'manual'
);

CREATE TABLE IF NOT EXISTS tracked_users (
    id TEXT PRIMARY KEY,
    project_id TEXT REFERENCES projects(id),
    user_id TEXT NOT NULL,
    generation BIGINT NOT NULL,
    started_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    stopped_at BIGINT,
    actor TEXT NOT NULL,
    stopped_by TEXT
);

CREATE TABLE IF NOT EXISTS tracking_installations (
    tracking_id TEXT NOT NULL REFERENCES tracked_users(id),
    installation_id TEXT NOT NULL REFERENCES installations(id),
    generation BIGINT NOT NULL,
    managed_revision BIGINT,
    command_id TEXT REFERENCES commands(id),
    last_issued_at BIGINT,
    suppressed BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (tracking_id, installation_id)
);

CREATE TABLE IF NOT EXISTS sessions (
    installation_id TEXT NOT NULL REFERENCES installations(id),
    id TEXT NOT NULL,
    application_id TEXT NOT NULL,
    build_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    started_at BIGINT NOT NULL,
    device TEXT,
    first_at BIGINT NOT NULL,
    last_at BIGINT NOT NULL,
    PRIMARY KEY (installation_id, id),
    FOREIGN KEY (application_id, build_id) REFERENCES builds(application_id, build_id)
);

CREATE TABLE IF NOT EXISTS records (
    installation_id TEXT NOT NULL,
    id TEXT NOT NULL,
    seq BIGINT NOT NULL,
    device_at BIGINT NOT NULL,
    received_at BIGINT NOT NULL,
    session_id TEXT NOT NULL,
    application_id TEXT NOT NULL,
    build_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    level TEXT NOT NULL,
    tag TEXT NOT NULL,
    message_folded TEXT NOT NULL,
    event_name TEXT NOT NULL,
    operation_id TEXT NOT NULL,
    content TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    retrace_status TEXT NOT NULL,
    restored_stack TEXT,
    retrace_error TEXT,
    PRIMARY KEY (installation_id, id),
    UNIQUE (installation_id, seq),
    FOREIGN KEY (installation_id, session_id) REFERENCES sessions(installation_id, id),
    FOREIGN KEY (application_id, build_id) REFERENCES builds(application_id, build_id)
);

CREATE TABLE IF NOT EXISTS command_records (
    command_id TEXT NOT NULL REFERENCES commands(id),
    installation_id TEXT NOT NULL,
    record_id TEXT NOT NULL,
    PRIMARY KEY (command_id, record_id),
    FOREIGN KEY (installation_id, record_id) REFERENCES records(installation_id, id)
);

CREATE TABLE IF NOT EXISTS receipts (
    installation_id TEXT NOT NULL REFERENCES installations(id),
    batch_id TEXT NOT NULL,
    command_id TEXT NOT NULL REFERENCES commands(id),
    fingerprint TEXT NOT NULL,
    accepted_at BIGINT NOT NULL,
    record_ids TEXT NOT NULL,
    PRIMARY KEY (installation_id, batch_id)
);

CREATE TABLE IF NOT EXISTS audit (
    id TEXT PRIMARY KEY,
    installation_id TEXT NOT NULL REFERENCES installations(id),
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    occurred_at BIGINT NOT NULL,
    details TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS installations_by_user ON installations (user_id, last_contact DESC);
CREATE INDEX IF NOT EXISTS commands_by_installation ON commands (installation_id, created_at DESC, id);
CREATE INDEX IF NOT EXISTS records_by_session ON records (installation_id, session_id, seq);
CREATE INDEX IF NOT EXISTS records_by_time ON records (installation_id, device_at);
CREATE INDEX IF NOT EXISTS records_by_build ON records (application_id, build_id, retrace_status);
CREATE INDEX IF NOT EXISTS retrace_queue ON records (retrace_status, received_at);
CREATE INDEX IF NOT EXISTS sessions_by_installation ON sessions (installation_id, started_at DESC, id);
CREATE INDEX IF NOT EXISTS audit_by_installation ON audit (installation_id, occurred_at DESC, id);
CREATE INDEX IF NOT EXISTS tracking_by_start ON tracked_users (started_at DESC, id);

CREATE TABLE IF NOT EXISTS tracking_upload_settings (
    tracking_id TEXT PRIMARY KEY REFERENCES tracked_users(id) ON DELETE CASCADE,
    upload_from BIGINT NOT NULL,
    interval_seconds BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS mapping_blobs (
    scope TEXT NOT NULL,
    sha TEXT NOT NULL,
    content BLOB NOT NULL,
    PRIMARY KEY (scope, sha)
);

CREATE INDEX IF NOT EXISTS builds_with_mappings ON builds (mapping_at DESC) WHERE mapping_at IS NOT NULL;
