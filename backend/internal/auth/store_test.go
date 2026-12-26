package auth

import (
	"context"
	"path/filepath"
	"testing"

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
