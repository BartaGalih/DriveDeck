-- DriveDeck initial schema.
-- Keep this file in sync with backend/migrations/001_initial.sql.
-- Migrations are applied automatically at startup.

PRAGMA foreign_keys = ON;

CREATE TABLE app_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    password_hash TEXT,
    password_hash_algorithm TEXT NOT NULL DEFAULT 'argon2id',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

INSERT INTO app_settings (id, password_hash, password_hash_algorithm, created_at, updated_at)
VALUES (1, NULL, 'argon2id', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);

CREATE TABLE sessions (
    id BLOB PRIMARY KEY CHECK (length(id) = 32),
    csrf_token_hash BLOB NOT NULL CHECK (length(csrf_token_hash) = 32),
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    user_agent TEXT,
    ip_address TEXT
);

CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE oauth_states (
    state_hash BLOB PRIMARY KEY CHECK (length(state_hash) = 32),
    session_id BLOB NOT NULL,
    expires_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    used_at TEXT,
    FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);

CREATE INDEX oauth_states_session_id_idx ON oauth_states (session_id);
CREATE INDEX oauth_states_expires_at_idx ON oauth_states (expires_at);

CREATE TABLE drive_accounts (
    id TEXT PRIMARY KEY,
    google_account_id TEXT NOT NULL UNIQUE,
    email TEXT NOT NULL UNIQUE,
    refresh_token_ciphertext BLOB NOT NULL,
    refresh_token_nonce BLOB NOT NULL CHECK (length(refresh_token_nonce) = 12),
    status TEXT NOT NULL CHECK (status IN ('connected', 'reconnect_required', 'connecting', 'disconnected')),
    status_message TEXT,
    storage_used_bytes INTEGER,
    storage_limit_bytes INTEGER,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_connected_at TEXT,
    last_synced_at TEXT
);

CREATE INDEX drive_accounts_status_idx ON drive_accounts (status);

CREATE TABLE drive_file_cache (
    account_id TEXT NOT NULL,
    drive_file_id TEXT NOT NULL,
    parent_id TEXT,
    name TEXT NOT NULL,
    mime_type TEXT NOT NULL,
    is_folder INTEGER NOT NULL CHECK (is_folder IN (0, 1)),
    size_bytes INTEGER,
    modified_time TEXT NOT NULL,
    md5_checksum TEXT,
    trashed INTEGER NOT NULL DEFAULT 0 CHECK (trashed IN (0, 1)),
    web_view_url TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (account_id, drive_file_id),
    FOREIGN KEY (account_id) REFERENCES drive_accounts (id) ON DELETE CASCADE
);

CREATE INDEX drive_file_cache_parent_idx ON drive_file_cache (account_id, parent_id, trashed, name);
CREATE INDEX drive_file_cache_modified_idx ON drive_file_cache (account_id, modified_time);

CREATE TABLE transfer_jobs (
    id TEXT PRIMARY KEY,
    source_account_id TEXT NOT NULL,
    destination_account_id TEXT NOT NULL,
    source_file_id TEXT NOT NULL,
    destination_file_id TEXT,
    operation TEXT NOT NULL CHECK (operation IN ('copy', 'move')),
    state TEXT NOT NULL CHECK (state IN ('pending', 'running', 'done', 'failed')),
    error_message TEXT,
    progress_bytes INTEGER,
    total_bytes INTEGER,
    retry_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    started_at TEXT,
    finished_at TEXT,
    FOREIGN KEY (source_account_id) REFERENCES drive_accounts (id) ON DELETE RESTRICT,
    FOREIGN KEY (destination_account_id) REFERENCES drive_accounts (id) ON DELETE RESTRICT
);

CREATE INDEX transfer_jobs_state_idx ON transfer_jobs (state, updated_at);
CREATE INDEX transfer_jobs_source_idx ON transfer_jobs (source_account_id, source_file_id);
