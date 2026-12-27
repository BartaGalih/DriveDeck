package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database/dbqueries"
)

const sessionLifetime = 24 * time.Hour

var ErrUnauthorized = errors.New("authentication required or credentials invalid")
var ErrInvalidOAuthState = errors.New("invalid or expired OAuth state")

const oauthStateLifetime = 10 * time.Minute

type Store struct {
	db      *sql.DB
	queries *dbqueries.Queries
}

type Session struct {
	ExpiresAt time.Time
	id        [32]byte
	csrf      string
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db, queries: dbqueries.New(db)}
}

func (store *Store) Bootstrap(ctx context.Context) error {
	stored, err := store.queries.GetOwnerPasswordHash(ctx)
	if err != nil {
		return fmt.Errorf("read owner settings: %w", err)
	}
	password, err := config.BootstrapPassword(stored.Valid)
	if err != nil || stored.Valid {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return fmt.Errorf("hash initial owner password: %w", err)
	}
	_, err = store.queries.InitializeOwnerPassword(ctx, passwordValue(hash))
	return err
}

func (store *Store) Login(ctx context.Context, password, previousToken string) (string, Session, error) {
	stored, err := store.queries.GetOwnerPasswordHash(ctx)
	if err != nil {
		return "", Session{}, err
	}
	if !stored.Valid || !verifyPassword(password, stored.String) {
		return "", Session{}, ErrUnauthorized
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", Session{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	token := base64.RawURLEncoding.EncodeToString(secret)
	session := makeSession(secret)
	session.ExpiresAt = now.Add(sessionLifetime)
	csrfHash := sha256.Sum256([]byte(session.csrf))
	err = store.transaction(ctx, func(queries *dbqueries.Queries) error {
		if _, err := queries.DeleteExpiredSessions(ctx, timestamp(now)); err != nil {
			return err
		}
		count, err := queries.CreateSession(ctx, dbqueries.CreateSessionParams{
			SessionID: session.id[:], CsrfHash: csrfHash[:], ExpiresAt: timestamp(session.ExpiresAt),
			CreatedAt: timestamp(now), OwnerHash: stored,
		})
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrUnauthorized
		}
		if previous, ok := decodeToken(previousToken); ok {
			return store.deleteSession(ctx, queries, previous)
		}
		return nil
	})
	if err != nil {
		return "", Session{}, err
	}
	return token, session, nil
}

func (store *Store) Session(ctx context.Context, token string) (Session, error) {
	secret, ok := decodeToken(token)
	if !ok {
		return Session{}, ErrUnauthorized
	}
	session := makeSession(secret)
	row, err := store.queries.GetActiveSession(ctx, dbqueries.GetActiveSessionParams{
		SessionID: session.id[:], Now: timestamp(time.Now()),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	csrfHash := sha256.Sum256([]byte(session.csrf))
	if subtle.ConstantTimeCompare(csrfHash[:], row.CsrfTokenHash) != 1 {
		return Session{}, ErrUnauthorized
	}
	session.ExpiresAt, err = time.Parse(time.RFC3339, row.ExpiresAt)
	return session, err
}

func (session Session) CSRFToken() string { return session.csrf }

func (session Session) ValidCSRF(token string) bool {
	return session.csrf != "" && subtle.ConstantTimeCompare([]byte(token), []byte(session.csrf)) == 1
}

func (store *Store) Logout(ctx context.Context, session Session) error {
	return store.queries.DeleteSession(ctx, session.id[:])
}

func (store *Store) ChangePassword(ctx context.Context, session Session, current, next string) error {
	if err := ValidateNewPassword(next); err != nil {
		return err
	}
	stored, err := store.queries.GetOwnerPasswordHash(ctx)
	if err != nil {
		return err
	}
	if !stored.Valid || !verifyPassword(current, stored.String) {
		return ErrUnauthorized
	}
	hash, err := hashPassword(next)
	if err != nil {
		return err
	}
	return store.transaction(ctx, func(queries *dbqueries.Queries) error {
		count, err := queries.ChangeOwnerPassword(ctx, dbqueries.ChangeOwnerPasswordParams{
			NewHash: passwordValue(hash), OldHash: stored, SessionID: session.id[:], Now: timestamp(time.Now()),
		})
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrUnauthorized
		}
		return queries.DeleteOtherSessions(ctx, session.id[:])
	})
}

func (store *Store) ResetPassword(ctx context.Context, password string) error {
	if err := ValidateNewPassword(password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	return store.transaction(ctx, func(queries *dbqueries.Queries) error {
		count, err := queries.SetOwnerPassword(ctx, passwordValue(hash))
		if err != nil {
			return err
		}
		if count != 1 {
			return errors.New("owner settings row not found")
		}
		return queries.DeleteAllSessions(ctx)
	})
}

func (store *Store) CreateOAuthState(ctx context.Context, session Session) (string, time.Time, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", time.Time{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	expiresAt := now.Add(oauthStateLifetime)
	state := base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(state))
	err := store.transaction(ctx, func(queries *dbqueries.Queries) error {
		if _, err := queries.DeleteExpiredOAuthStates(ctx, timestamp(now)); err != nil {
			return err
		}
		return queries.CreateOAuthState(ctx, dbqueries.CreateOAuthStateParams{
			StateHash: hash[:], SessionID: session.id[:], ExpiresAt: timestamp(expiresAt), CreatedAt: timestamp(now),
		})
	})
	return state, expiresAt, err
}

func (store *Store) ConsumeOAuthState(ctx context.Context, session Session, state string) error {
	if len(state) != 43 {
		return ErrInvalidOAuthState
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(state); err != nil {
		return ErrInvalidOAuthState
	}
	hash := sha256.Sum256([]byte(state))
	rows, err := store.queries.ConsumeOAuthState(ctx, dbqueries.ConsumeOAuthStateParams{
		Now: sql.NullString{String: timestamp(time.Now()), Valid: true}, StateHash: hash[:], SessionID: session.id[:],
	})
	if err != nil {
		return err
	}
	if rows != 1 {
		return ErrInvalidOAuthState
	}
	return nil
}

func (store *Store) transaction(ctx context.Context, run func(*dbqueries.Queries) error) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(store.queries.WithTx(tx)); err != nil {
		return err
	}
	return tx.Commit()
}

func (store *Store) deleteSession(ctx context.Context, queries *dbqueries.Queries, secret []byte) error {
	id := sha256.Sum256(secret)
	return queries.DeleteSession(ctx, id[:])
}

func makeSession(secret []byte) Session {
	csrf := sha256.Sum256(append([]byte("DriveDeck CSRF v1:"), secret...))
	return Session{id: sha256.Sum256(secret), csrf: base64.RawURLEncoding.EncodeToString(csrf[:])}
}

func decodeToken(token string) ([]byte, bool) {
	if len(token) != 43 {
		return nil, false
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return secret, err == nil
}

func passwordValue(hash string) sql.NullString { return sql.NullString{String: hash, Valid: true} }

func timestamp(value time.Time) string { return value.UTC().Format(time.RFC3339) }
