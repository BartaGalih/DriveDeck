# DriveDeck contributor instructions

## Stack

- Backend: Go, Chi, `sqlc`, and `modernc.org/sqlite` with `CGO_ENABLED=0`.
- Frontend: React, Vite, TypeScript, Tailwind CSS, shadcn/ui, lucide icons, and Inter with `system-ui, sans-serif` as the fallback.
- Deployment: one multi-stage root `Dockerfile`; the Go binary embeds `backend/web/dist`.
- Runtime data: SQLite and other mutable data live under `/data` in production.

## Folder layout

- `backend/cmd/server`: server entry point and CLI commands.
- `backend/migrations`: numbered SQL migrations applied automatically at startup.
- `backend/web/dist`: generated frontend assets embedded into the Go binary.
- `web`: React/Vite/TypeScript source and frontend tests.
- `api/openapi.yaml`: versioned HTTP API contract.
- `docs/PRD.md`: product behavior and scope.
- `docs/design.md`: visual and interaction design.
- `docs/schema.sql`: copy of migration `001` and the canonical initial schema reference.
- `docs/plan.md`: small, testable implementation tasks.

## Build and test commands

Run commands from the repository root.

```sh
rtk go test ./...
rtk env CGO_ENABLED=0 go test ./...
rtk go build ./backend/cmd/server
rtk go run ./backend/cmd/server
rtk proxy go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate
rtk npm --prefix web ci
rtk npm --prefix web run dev
rtk npm --prefix web run build
rtk npm --prefix web run lint
rtk docker build -t drivedeck .
```

The frontend build must produce `backend/web/dist` before the Go binary or Docker image is built. Keep generated assets out of hand-written source directories.

Regenerate the typed SQLite access layer with the pinned sqlc version using the command above. Keep the generator version pinned at `v1.30.0` so generated code remains reproducible.

## Startup configuration

| Environment variable | Behavior |
|---|---|
| `DRIVEDECK_DATABASE_PATH` | SQLite file path; defaults to `/data/drivedeck.db`. |
| `DRIVEDECK_COOKIE_MODE` | Defaults to `secure`. Use `local` only on a loopback-only development server, never behind a public proxy. |
| `DRIVEDECK_TOKEN_ENCRYPTION_KEY` | Required: generate a random 32-byte key with `openssl rand -base64 32`. Keep it out of logs and source control. |
| `DRIVEDECK_INITIAL_PASSWORD` | Required only if SQLite has no stored owner password hash. |
| `DRIVEDECK_GOOGLE_CLIENT_ID`, `DRIVEDECK_GOOGLE_CLIENT_SECRET`, `DRIVEDECK_GOOGLE_REDIRECT_URI`, `DRIVEDECK_GOOGLE_CONSENT_AUDIENCE`, `DRIVEDECK_GOOGLE_APP_STATUS` | Set all five to enable Google OAuth, or leave all five unset to disable it. Audience must be `external`, app status must be `production`, and the redirect URI must use `/api/v1/drive/accounts/connect/callback` and HTTPS, except that `local` mode allows loopback HTTP and requires a loopback host. The configured OAuth scope is the full Google Drive scope. |

At startup, call `config.Load` before opening the database. After migrations and the owner hash lookup, call `config.BootstrapPassword` with whether a hash exists. When it returns a password, hash and persist it before serving requests. A database lookup error is a startup failure, not evidence that the hash is absent.

Run the configuration tests with `rtk proxy env CGO_ENABLED=0 go test ./backend/internal/config`.

## Security rules

- The app has one local owner. On first start, if SQLite has no password hash, hash `DRIVEDECK_INITIAL_PASSWORD` with Argon2id and store only the hash. Refuse to start if neither the stored hash nor the environment variable exists. Ignore later changes to `DRIVEDECK_INITIAL_PASSWORD`.
- The owner password change requires the current password, stores a new Argon2id hash, and revokes every other session. The forgotten-password CLI reset must use the same hash format and must not print the password or hash.
- Store sessions in SQLite. Session cookies are opaque, `HttpOnly`, `SameSite=Lax`, and `Secure` outside explicitly enabled local development. Never put credentials, refresh tokens, OAuth codes, or Google access tokens in browser storage or URLs after the OAuth callback.
- Protect state-changing requests with CSRF tokens. OAuth state is server-side, tied to the initiating session, single-use, and expires after 10 minutes.
- `DRIVEDECK_TOKEN_ENCRYPTION_KEY` is a random 32-byte base64-encoded key. Encrypt every Google refresh token with AES-256-GCM and a new random nonce. Never log the key, nonce plus ciphertext, tokens, authorization codes, or file contents.
- Drive refresh-token encryption uses the stored `google_account_id` as AES-GCM associated data. Use that same value when decrypting. Do not record OAuth callback query strings in reverse-proxy access logs.
- Do not log request bodies, authorization headers, cookies, Drive API tokens, or file content. Avoid logging raw OAuth query parameters.
- Use HTTPS in deployed environments. Validate redirect URIs and OAuth state. Apply login rate limiting and generic authentication errors.
- Treat Drive file content as untrusted. Preview HTML and SVG without executing scripts in the app origin; use a sandboxed or non-executable representation.
- Use parameterized SQL through `sqlc`. Keep foreign keys enabled and preserve the original file when a future transfer verification fails.
- Do not add analytics, tracking, public sign-up, upgrade prompts, or placeholder people/company data.

## UI rules

Follow `docs/design.md` for all UI, layout, copy, interaction, accessibility, color, spacing, responsive behavior, and component choices. The PRD decides what the product does; `docs/design.md` decides how it looks. Use lucide icons for icon buttons, provide accessible labels and tooltips, keep keyboard access complete, and respect reduced motion.

