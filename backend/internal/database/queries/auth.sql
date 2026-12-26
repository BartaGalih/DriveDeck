-- name: GetOwnerPasswordHash :one
SELECT password_hash FROM app_settings WHERE id = 1;

-- name: InitializeOwnerPassword :execrows
UPDATE app_settings SET password_hash = sqlc.arg(new_hash), updated_at = CURRENT_TIMESTAMP
WHERE id = 1 AND password_hash IS NULL;

-- name: SetOwnerPassword :execrows
UPDATE app_settings SET password_hash = sqlc.arg(new_hash), updated_at = CURRENT_TIMESTAMP WHERE id = 1;

-- name: ChangeOwnerPassword :execrows
UPDATE app_settings SET password_hash = sqlc.arg(new_hash), updated_at = CURRENT_TIMESTAMP
WHERE id = 1 AND password_hash = sqlc.arg(old_hash)
AND EXISTS (SELECT 1 FROM sessions WHERE sessions.id = sqlc.arg(session_id) AND sessions.expires_at > sqlc.arg(now));

-- name: CreateSession :execrows
INSERT INTO sessions (id, csrf_token_hash, expires_at, created_at, last_seen_at)
SELECT sqlc.arg(session_id), sqlc.arg(csrf_hash), sqlc.arg(expires_at), sqlc.arg(created_at), sqlc.arg(created_at)
FROM app_settings WHERE id = 1 AND password_hash = sqlc.arg(owner_hash);

-- name: GetActiveSession :one
SELECT id, csrf_token_hash, expires_at FROM sessions WHERE id = sqlc.arg(session_id) AND expires_at > sqlc.arg(now);

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = ?;

-- name: DeleteOtherSessions :exec
DELETE FROM sessions WHERE id != ?;

-- name: DeleteAllSessions :exec
DELETE FROM sessions;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at <= ?;

-- name: CreateOAuthState :exec
INSERT INTO oauth_states (state_hash, session_id, expires_at, created_at) VALUES (?, ?, ?, ?);

-- name: ConsumeOAuthState :execrows
UPDATE oauth_states SET used_at = sqlc.arg(now)
WHERE state_hash = sqlc.arg(state_hash) AND session_id = sqlc.arg(session_id)
AND used_at IS NULL AND expires_at > sqlc.arg(now);

-- name: DeleteExpiredOAuthStates :execrows
DELETE FROM oauth_states WHERE expires_at <= ?;
