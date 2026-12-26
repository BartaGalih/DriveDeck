-- name: GetDriveAccount :one
SELECT * FROM drive_accounts WHERE id = ?;

-- name: ListDriveAccounts :many
SELECT id, email, status, status_message, storage_used_bytes, storage_limit_bytes, created_at, updated_at
FROM drive_accounts ORDER BY email, id;

-- name: UpsertDriveAccount :exec
INSERT INTO drive_accounts (
    id, google_account_id, email, refresh_token_ciphertext, refresh_token_nonce,
    status, storage_used_bytes, storage_limit_bytes, created_at, updated_at, last_connected_at
) VALUES (?, ?, ?, ?, ?, 'connected', ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
ON CONFLICT (google_account_id) DO UPDATE SET
    email = excluded.email, refresh_token_ciphertext = excluded.refresh_token_ciphertext,
    refresh_token_nonce = excluded.refresh_token_nonce, status = 'connected', status_message = NULL,
    storage_used_bytes = excluded.storage_used_bytes, storage_limit_bytes = excluded.storage_limit_bytes,
    updated_at = CURRENT_TIMESTAMP, last_connected_at = CURRENT_TIMESTAMP;

-- name: SetDriveAccountStatus :exec
UPDATE drive_accounts SET status = ?, status_message = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: DeleteDriveAccount :execrows
DELETE FROM drive_accounts WHERE id = ?;

-- name: UpsertDriveFile :exec
INSERT INTO drive_file_cache (
    account_id, drive_file_id, parent_id, name, mime_type, is_folder, size_bytes,
    modified_time, md5_checksum, trashed, web_view_url, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
ON CONFLICT (account_id, drive_file_id) DO UPDATE SET
    parent_id = excluded.parent_id, name = excluded.name, mime_type = excluded.mime_type,
    is_folder = excluded.is_folder, size_bytes = excluded.size_bytes, modified_time = excluded.modified_time,
    md5_checksum = excluded.md5_checksum, trashed = excluded.trashed, web_view_url = excluded.web_view_url,
    updated_at = CURRENT_TIMESTAMP;

-- name: GetCachedDriveFile :one
SELECT * FROM drive_file_cache WHERE account_id = ? AND drive_file_id = ?;
