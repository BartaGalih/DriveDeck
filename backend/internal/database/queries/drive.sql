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

-- name: CreateTransferJob :exec
INSERT INTO transfer_jobs (
    id, source_account_id, destination_account_id, source_file_id,
    operation, state, total_bytes, confirm_native_move, source_file_name, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, 'pending', ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP);

-- name: GetTransferJob :one
SELECT * FROM transfer_jobs WHERE id = ?;

-- name: ListTransferJobs :many
SELECT * FROM transfer_jobs ORDER BY created_at DESC, id DESC LIMIT ?;

-- name: ListPendingTransferJobs :many
SELECT * FROM transfer_jobs WHERE state = 'pending' ORDER BY created_at, id LIMIT ?;

-- name: ClaimTransferJob :execrows
UPDATE transfer_jobs
SET state = 'running', error_message = NULL, started_at = CURRENT_TIMESTAMP,
    finished_at = NULL, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state = 'pending';

-- name: FailTransferJob :exec
UPDATE transfer_jobs
SET state = 'failed', error_message = ?, retry_count = retry_count + 1,
    finished_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state = 'running';

-- name: RetryTransferJob :execrows
UPDATE transfer_jobs
SET state = 'pending', error_message = NULL, progress_bytes = 0,
    started_at = NULL, finished_at = NULL, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state = 'failed';

-- name: DeleteFinishedTransferJob :execrows
DELETE FROM transfer_jobs WHERE id = ? AND state IN ('done', 'failed');

-- name: RecoverInterruptedTransferJobs :exec
UPDATE transfer_jobs
SET state = 'pending', error_message = 'Transfer interrupted by server restart.',
    started_at = NULL, updated_at = CURRENT_TIMESTAMP
WHERE state = 'running';

-- name: UpdateTransferJobProgress :exec
UPDATE transfer_jobs
SET progress_bytes = ?, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state = 'running';

-- name: SetTransferPermissionID :exec
UPDATE transfer_jobs SET temporary_permission_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: ClearTransferPermissionID :exec
UPDATE transfer_jobs SET temporary_permission_id = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ?;

-- name: CompleteTransferJob :exec
UPDATE transfer_jobs
SET state = 'done', destination_file_id = ?, progress_bytes = total_bytes,
    error_message = NULL, finished_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
WHERE id = ? AND state = 'running';
