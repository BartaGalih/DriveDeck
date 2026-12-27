# DriveDeck

DriveDeck is a self-hosted web app for managing multiple Google Drive accounts from one owner login.

## Local development

Build the React app first so Go can embed `backend/web/dist`:

```sh
mkdir -p .local
export DRIVEDECK_TOKEN_ENCRYPTION_KEY="$(openssl rand -base64 32)"
export DRIVEDECK_INITIAL_PASSWORD='choose-a-long-password'
export DRIVEDECK_COOKIE_MODE=local
export DRIVEDECK_DATABASE_PATH="$PWD/.local/drivedeck.db"
export DRIVEDECK_LISTEN_ADDR=127.0.0.1:8080
export DRIVEDECK_GOOGLE_CLIENT_ID='your-client-id.apps.googleusercontent.com'
export DRIVEDECK_GOOGLE_CLIENT_SECRET='your-client-secret'
export DRIVEDECK_GOOGLE_REDIRECT_URI='http://127.0.0.1:8080/api/v1/drive/accounts/connect/callback'
export DRIVEDECK_GOOGLE_CONSENT_AUDIENCE=external
export DRIVEDECK_GOOGLE_APP_STATUS=production

npm --prefix web ci
npm --prefix web run build
CGO_ENABLED=0 go run ./backend/cmd/server
```

Open `http://127.0.0.1:8080`. The initial password is stored as an Argon2id hash on first startup; changing `DRIVEDECK_INITIAL_PASSWORD` later does not change it.

Register the exact value of `DRIVEDECK_GOOGLE_REDIRECT_URI` in the Google OAuth client before connecting an account. These settings are read from the process environment; DriveDeck does not load `.env` files automatically.

## Docker / Dockploy

The root `Dockerfile` builds the frontend, compiles a CGO-free Go binary, and runs it as a non-root user. Mount `/data` as persistent storage and provide the encryption key separately from the database backup.

Required runtime variables:

- `DRIVEDECK_TOKEN_ENCRYPTION_KEY`: random 32-byte key, base64 encoded.
- `DRIVEDECK_INITIAL_PASSWORD`: required only on the first startup of a new database.

Optional variables include `DRIVEDECK_DATABASE_PATH` (defaults to `/data/drivedeck.db`), `DRIVEDECK_LISTEN_ADDR` (defaults to `0.0.0.0:8080`), and the five `DRIVEDECK_GOOGLE_*` OAuth settings documented in `AGENTS.md`.

Build and run locally:

```sh
export DRIVEDECK_TOKEN_ENCRYPTION_KEY="$(openssl rand -base64 32)"
docker build -t drivedeck .
docker run --rm -p 8080:8080 \
  -v drivedeck-data:/data \
  -e DRIVEDECK_TOKEN_ENCRYPTION_KEY="$DRIVEDECK_TOKEN_ENCRYPTION_KEY" \
  -e DRIVEDECK_INITIAL_PASSWORD='choose-a-long-password' \
  drivedeck
```

Keep the same encryption key for future runs and upgrades; changing it makes existing encrypted Drive credentials unreadable.

For production, keep `/data` backed up and store a separate recovery copy of `DRIVEDECK_TOKEN_ENCRYPTION_KEY`. Use HTTPS at the Dockploy/Traefik edge.

## Checks

```sh
npm --prefix web run lint
npm --prefix web run build
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build ./backend/cmd/server
docker build -t drivedeck .
```
