# DriveDeck implementation plan

This plan covers milestones 1 and 2 only. Each task is intentionally small and has a directly testable result.

## Milestone 1: contract, schema, and app login

1. **Define configuration and startup validation.** Load the database path, cookie mode, OAuth settings, and encryption key. Require a 32-byte base64 `DRIVEDECK_TOKEN_ENCRYPTION_KEY`; require `DRIVEDECK_INITIAL_PASSWORD` only when SQLite has no password hash. Test invalid and missing configuration failures.
2. **Add migration 001.** Copy `docs/schema.sql` to `backend/migrations/001_initial.sql`, apply migrations transactionally at startup, and record applied versions. Test a fresh database and a second startup without duplicate application.
3. **Generate the database access layer.** Configure `sqlc` for SQLite and add queries for app settings, sessions, OAuth states, accounts, and file-cache rows. Test foreign keys and expiry/cleanup queries.
4. **Bootstrap the owner password.** Hash `DRIVEDECK_INITIAL_PASSWORD` with Argon2id exactly once when no hash exists. Ignore later environment changes. Test first start, restart, and missing-password refusal.
5. **Implement login and sessions.** Add login, session lookup, logout, expiration, login rate limiting, secure cookie attributes, and CSRF token issuance/validation. Test success, wrong password, expired session, CSRF rejection, and local-development cookie behavior.
6. **Implement password change.** Require the current password, store a new Argon2id hash, keep the current session, and revoke every other session. Test wrong current password, weak new password, successful change, and revocation of other sessions.
7. **Add the password-reset CLI command.** Provide a non-interactive-safe command that prompts for a new password without echoing it, replaces the stored hash, and invalidates all sessions. Test the command against a temporary database and verify no secret is printed.
8. **Publish and validate the API contract.** Keep `api/openapi.yaml` aligned with the handlers and verify that unauthenticated, authenticated, CSRF-protected, and error responses match the contract.
9. **Add the server shell and health endpoint.** Start Chi, apply middleware, expose `/api/v1/health`, and serve the embedded frontend fallback. Test health, startup failure, and unknown API routes.

## Milestone 2: one Google account and file listing

1. **Configure Google OAuth.** Validate client ID, client secret, redirect URI, published/external consent settings, and the full Drive scope. Test missing configuration and redirect-URI mismatch handling.
2. **Create server-side OAuth state.** Generate a cryptographically random state, store only its hash tied to the current session, expire it after 10 minutes, and consume it once. Test reuse, expiry, wrong session, and callback cancellation.
3. **Complete account connection.** Exchange the authorization code, fetch the Google account identity and storage quota, encrypt the refresh token with AES-256-GCM and a fresh nonce, and persist the account. Test reconnecting an existing account and prove plaintext tokens are absent from SQLite and logs.
4. **Add account listing and disconnect.** Return account email, status, quota, and reconnect errors. Disconnect by deleting the encrypted credential and cached metadata. Test authorization, idempotent account lookup, and cleanup.
5. **Build the Drive client boundary.** Wrap the official Drive v3 client so access tokens remain backend-only, refresh failures mark the account `reconnect_required`, and API errors become safe application errors. Test token refresh failure and rate-limit handling.
6. **List one account’s files.** Implement folder filtering, page size, ordering, cache upserts, and opaque continuation cursors. Test root listing, folder listing, stable pagination, unknown sizes, folders, and trashed-file filtering.
7. **Add the milestone 2 frontend workflow.** Implement login, logout, password change, connect-account flow, account status, folder navigation, loading skeletons, empty states, and file rows using `docs/design.md`. Test keyboard access and responsive states at the documented breakpoints.
8. **Embed and package the frontend.** Build `web` into `backend/web/dist`, embed it from Go, and build the root Docker image with CGO disabled. Test a clean Docker build and serving the embedded app from the binary.
9. **Run milestone acceptance tests.** Verify the full path from first start through login, OAuth connection, account display, and paginated file listing without exposing credentials to the browser.

