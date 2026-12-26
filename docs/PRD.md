# PRD: DriveDeck

## Overview

DriveDeck is a self-hosted web app that shows the files of several Google Drive accounts in one place and lets the owner manage and transfer files between them. It has a single user: the owner.

## Goals

- Browse and search all connected accounts from one screen.
- Upload, download, rename and trash files in any account.
- Copy or move files between accounts without losing data.

## Out of scope for version 1

- Multiple app users or public sign-up.
- Splitting one file across accounts.
- Editing documents inside the app.
- Folder transfers, ownership transfer, mobile apps and offline sync.

## Requirements

### App login and accounts

- The owner signs in to the app before seeing any data.
- On first start, if no password hash exists, the app hashes `DRIVEDECK_INITIAL_PASSWORD` with Argon2id and stores the hash in SQLite. It refuses to start if neither a stored hash nor the environment variable exists. Later changes to the environment variable are ignored.
- The owner can change the password in the app after entering the current password. A successful change signs out all other sessions.
- A CLI command can reset a forgotten password and signs out all sessions.
- App login uses SQLite-backed sessions and secure HttpOnly cookies. Non-Secure cookies are allowed only for local development.
- The owner can connect and disconnect Google accounts through OAuth.
- Each account shows its email, used and free space, and a reconnect prompt if its token stops working.

### Files

- List folders and files per account, plus a merged view labelled by account.
- Search by filename across all accounts.
- Upload to a chosen account using resumable uploads.
- Download, rename and move to trash. Google Docs, Sheets and Slides are exported on download.

### File preview

- Clicking a file opens a preview without saving it to the computer, with download and close actions.
- Supported: images, PDF, plain text and code, audio and video.
- Google Docs, Sheets and Slides are previewed as an exported PDF. If export fails, offer to open the file in Google Drive.
- Stream content through the backend, with range requests for audio and video. Google tokens never reach the browser.
- Unsupported or very large files show their details and a download button.
- Treat file content as untrusted: never run HTML or SVG scripts in the app’s origin.
- Done when each supported type opens from any connected account.

### Drag and drop

- Drop files from the computer onto a folder or account to upload them.
- Drag a file or folder onto another folder in the same account to move it there.
- Drag a single file onto another account to open a Copy or Move choice. It follows the transfer rules below.
- Drag files or folders onto a Trash target to move them to Google Drive trash, with an Undo option. Nothing is permanently deleted.
- Highlight valid drop targets and reject invalid ones, such as a folder dropped into itself.
- Every drag action is also available from a menu, for keyboard and touch users.
- Done when each drop above works, and Undo restores a trashed item.

### Transfers

- Copy a single file from account A to account B: share with B, copy as B, verify, then remove the temporary share.
- If Google blocks the copy, stream the file through the server instead.
- Move means copy, verify, then trash the original. The original is never trashed if verification fails.
- Verify size and checksum where Drive provides them. For Google-native files, confirm the copy exists with the expected name and type, and keep the original unless the owner confirms the move.
- Show job status (pending, running, done, failed), with retry. Jobs survive a server restart.
- Warn that links, sharing settings, comments and version history may not carry over.

## Technical design

- Backend: Go with Chi, the official Drive v3 and OAuth2 libraries.
- Database: SQLite with sqlc.
- Frontend: React, Vite, TypeScript, Tailwind and shadcn/ui, embedded in the Go binary.
- Deployment: Dockploy on a VPS, built from the GitHub repo with one multi-stage Dockerfile. A single instance, with SQLite on a persistent volume at /data. Dockploy’s Traefik handles HTTPS. Secrets and settings come from environment variables. Back up /data, and keep a separate copy of the encryption key.
- OAuth: External user type, published In production, with the full drive scope.

Data stored: accounts (email, encrypted refresh token, status), file metadata cache, and transfer jobs (source, destination, state, error).

## Security

- Encrypt refresh tokens with a key kept outside the database.
- Never log tokens or file contents.
- Use HTTPS, secure session cookies, CSRF protection, OAuth state checks and login rate limiting.

## Milestones

1. API contract, database schema and app login.
2. Connect one account and list its files.
3. Multiple accounts, merged view and search.
4. Upload, download, preview, rename and trash, with drag and drop for upload, folder moves and trash.
5. Copy between accounts, then move, including drag onto an account.

## Acceptance criteria

- Two or more accounts can be connected and stay connected for more than seven days.
- A search returns matches from every connected account.
- A 1 GB upload and download succeeds without loading the whole file into memory.
- A transfer interrupted by a restart resumes or fails cleanly, with no lost original and no unnoticed duplicate.
- No token appears in logs or in plain text in the database.
