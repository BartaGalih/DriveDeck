package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"path/filepath"
	"testing"
	"time"

	"drivedeck/backend/internal/database"
)

func testStore(t *testing.T, password string) *Store {
	t.Helper()
	db, err := database.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	t.Setenv("DRIVEDECK_INITIAL_PASSWORD", password)
	return NewStore(db)
}

func TestStoreBootstrapIsIdempotentAndLoginCreatesSession(t *testing.T) {
	store := testStore(t, "initial secure password")
	if err := store.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DRIVEDECK_INITIAL_PASSWORD", "changed environment password")
	if err := store.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	token, session, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || session.CSRFToken() == "" {
		t.Fatal("expected opaque session and CSRF tokens")
	}
	if _, err := store.Session(context.Background(), token); err != nil {
		t.Fatal(err)
	}
}

func TestStoreChangePasswordRevokesOtherSessions(t *testing.T) {
	store := testStore(t, "initial secure password")
	if err := store.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	firstToken, firstSession, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	secondToken, _, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ChangePassword(context.Background(), firstSession, "initial secure password", "new secure password"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Session(context.Background(), firstToken); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Session(context.Background(), secondToken); err == nil {
		t.Fatal("expected other session to be revoked")
	}
	if _, _, err := store.Login(context.Background(), "initial secure password", ""); err == nil {
		t.Fatal("old password still worked")
	}
	if _, _, err := store.Login(context.Background(), "new secure password", ""); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthStateIsSessionBoundSingleUseAndHasTenMinuteExpiry(t *testing.T) {
	store := testStore(t, "initial secure password")
	if err := store.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, first, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	state, expiresAt, err := store.CreateOAuthState(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	if len(state) != 43 {
		t.Fatalf("expected 43-character state, got %d", len(state))
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(state); err != nil {
		t.Fatal(err)
	}
	if remaining := time.Until(expiresAt); remaining < 9*time.Minute || remaining > 10*time.Minute+time.Second {
		t.Fatalf("unexpected OAuth state lifetime: %s", remaining)
	}
	var stored []byte
	if err := store.db.QueryRow("SELECT state_hash FROM oauth_states").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(state))
	if string(stored) != string(hash[:]) || string(stored) == state {
		t.Fatal("OAuth state was not stored as a hash")
	}
	if err := store.ConsumeOAuthState(context.Background(), second, state); err == nil {
		t.Fatal("wrong session consumed OAuth state")
	}
	if err := store.ConsumeOAuthState(context.Background(), first, state); err != nil {
		t.Fatal(err)
	}
	if err := store.ConsumeOAuthState(context.Background(), first, state); err == nil {
		t.Fatal("OAuth state was reusable")
	}
}

func TestOAuthStateExpiryAndMalformedValues(t *testing.T) {
	store := testStore(t, "initial secure password")
	if err := store.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, session, err := store.Login(context.Background(), "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := store.CreateOAuthState(context.Background(), session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE oauth_states SET expires_at = ?", time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := store.ConsumeOAuthState(context.Background(), session, state); err == nil {
		t.Fatal("expired OAuth state was accepted")
	}
	for _, malformed := range []string{"", "short", "not-valid-state................................................................"} {
		if err := store.ConsumeOAuthState(context.Background(), session, malformed); err == nil {
			t.Fatal("malformed OAuth state was accepted")
		}
	}
	_ = sql.ErrNoRows
}
