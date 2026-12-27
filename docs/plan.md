# DriveDeck implementation plan

Each task is intentionally small and has a directly testable result.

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

## Milestone 3: merged files and search

1. **Add merged account listing.** Fetch a page from every connected account, label each file with its account email, sort the merged result, and cache metadata. Test multiple accounts and independent pagination.
2. **Add cross-account filename search.** Query all connected accounts with an escaped Drive filename filter, preserving opaque cursor bindings to the exact query and account set. Test matches from every account, empty results, and invalid cursor reuse.
3. **Build the merged view.** Add an All files entry, account labels, global filename search, load-more behavior, and folder navigation back to the owning account. Test the connected, empty, searching, loading, and error states across desktop and mobile layouts.
4. **Verify merged-view acceptance.** Confirm files from all connected accounts appear, searches cover every connected account, and pagination never repeats or skips an account's page.

## Milestone 4: file actions, preview, and drag and drop

1. **Upload into a chosen folder.** Use the resumable Drive upload endpoint and a staged disk file so large uploads do not accumulate in memory. Test cancellation, limits, nested folder upload, and errors.
2. **Stream downloads and previews.** Proxy file content with range support; export Google-native documents to PDF; sandbox supported previews and reject active HTML/SVG inline. Test byte ranges, content types, exports, and unsafe types.
3. **Rename and trash files.** Add account-scoped rename, move-to-trash, and restore endpoints with CSRF. Test same-folder caching, Undo, invalid account/file IDs, and provider errors.
4. **Build file action menus and preview UI.** Add preview, download, rename, trash, and upload destination controls with accessible labels and loading/errors. Test keyboard interaction and reduced-motion layout.
5. **Add drag and drop uploads and folder moves.** Accept local files on account/folder targets; move Drive files/folders only within their account; reject self-descendant moves. Test valid and invalid target behavior.
6. **Add drag and drop trash with Undo.** Trash dragged Drive items and restore them through Undo; keep equivalent menu actions. Test cancellation and retry behavior.
7. **Verify milestone acceptance.** Confirm a large upload/download streams without memory-sized buffering, supported previews render safely, and trash Undo restores the item.

## Milestone 5: verified cross-account transfers

1. **Persist transfer jobs.** Add sqlc queries and authenticated, CSRF-protected create/list/retry endpoints. Validate that source and destination accounts differ and both exist, and reject folders. Test validation and persistence across restart.
2. **Copy and verify one file.** Copy across accounts using temporary destination access, verify destination metadata plus size and checksum when available, then always remove temporary access. Test success, provider failures, and cleanup.
3. **Add a streaming fallback.** When Drive-side copy is unavailable, stream through disk-backed staging without buffering the file in memory. Test interruption, size limits, and cleanup.
4. **Implement durable job execution.** Process pending jobs with bounded concurrency, persist progress and safe errors, and recover interrupted jobs on startup. Test restart recovery and retry behavior.
5. **Implement safe move semantics.** Trash the source only after copy verification; preserve it on every failure and for Google-native files unless explicitly confirmed. Test verification failure and source preservation.
6. **Build the transfer tray and cross-account drop flow.** Show pending, running, done, and failed jobs with retry, destination choice, and a warning about metadata that may not carry over. Test keyboard access and responsive states against `docs/design.md`.
7. **Verify milestone acceptance.** Confirm two-account copy and move, restart recovery, retry, verification, and no-loss behavior end to end.

