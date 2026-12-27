package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"drivedeck/backend/internal/database/dbqueries"
	_ "modernc.org/sqlite"
)

func TestOpenAppliesInitialMigration(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "drivedeck.db")
	db, err := Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	assertMigrationState(t, db)
}

func TestOpenDoesNotReapplyMigrations(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "drivedeck.db")
	for attempt := 0; attempt < 2; attempt++ {
		db, err := Open(context.Background(), databasePath)
		if err != nil {
			t.Fatal(err)
		}
		assertMigrationState(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenEnablesForeignKeys(t *testing.T) {
	databasePath := filepath.Join(t.TempDir(), "drivedeck.db")
	db, err := Open(context.Background(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var enabled int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	if enabled != 1 {
		t.Fatal("foreign keys are disabled")
	}
	if _, err := db.Exec(`INSERT INTO drive_file_cache (
		account_id, drive_file_id, name, mime_type, is_folder, modified_time, created_at, updated_at
	) VALUES ('missing', 'file', 'name', 'text/plain', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err == nil {
		t.Fatal("expected the foreign-key constraint to reject an unknown account")
	}
}

func TestTwoWorkersCannotClaimSameTransferJob(t *testing.T) {
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "claims.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	queries := dbqueries.New(db)
	for _, accountID := range []string{"source", "destination"} {
		err := queries.UpsertDriveAccount(context.Background(), dbqueries.UpsertDriveAccountParams{
			ID: accountID, GoogleAccountID: "google-" + accountID, Email: accountID + "@example.test",
			RefreshTokenCiphertext: []byte{1}, RefreshTokenNonce: make([]byte, 12),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := queries.CreateTransferJob(context.Background(), dbqueries.CreateTransferJobParams{
		ID: "job-1", SourceAccountID: "source", DestinationAccountID: "destination",
		SourceFileID: "file-1", Operation: "copy",
	}); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan int64, 2)
	errors := make(chan error, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			claimed, err := queries.ClaimTransferJob(context.Background(), "job-1")
			if err != nil {
				errors <- err
				return
			}
			results <- claimed
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	close(errors)
	for err := range errors {
		t.Errorf("claim transfer job: %v", err)
	}

	claimedCount := int64(0)
	for claimed := range results {
		claimedCount += claimed
	}
	if claimedCount != 1 {
		t.Fatalf("workers claimed the job %d times, want exactly once", claimedCount)
	}
}

func TestFailedTransferCanBeRetriedAndClaimedAgain(t *testing.T) {
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	queries := dbqueries.New(db)
	for _, accountID := range []string{"source", "destination"} {
		if err := queries.UpsertDriveAccount(context.Background(), dbqueries.UpsertDriveAccountParams{
			ID: accountID, GoogleAccountID: "google-" + accountID, Email: accountID + "@example.test",
			RefreshTokenCiphertext: []byte{1}, RefreshTokenNonce: make([]byte, 12),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := queries.CreateTransferJob(context.Background(), dbqueries.CreateTransferJobParams{
		ID: "retry-job", SourceAccountID: "source", DestinationAccountID: "destination",
		SourceFileID: "file-1", Operation: "copy",
	}); err != nil {
		t.Fatal(err)
	}
	if claimed, err := queries.ClaimTransferJob(context.Background(), "retry-job"); err != nil || claimed != 1 {
		t.Fatalf("initial claim: claimed=%d err=%v", claimed, err)
	}
	if err := queries.FailTransferJob(context.Background(), dbqueries.FailTransferJobParams{ErrorMessage: sql.NullString{String: "temporary failure", Valid: true}, ID: "retry-job"}); err != nil {
		t.Fatal(err)
	}
	if retried, err := queries.RetryTransferJob(context.Background(), "retry-job"); err != nil || retried != 1 {
		t.Fatalf("retry: updated=%d err=%v", retried, err)
	}
	if claimed, err := queries.ClaimTransferJob(context.Background(), "retry-job"); err != nil || claimed != 1 {
		t.Fatalf("reclaimed retry: claimed=%d err=%v", claimed, err)
	}
	job, err := queries.GetTransferJob(context.Background(), "retry-job")
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "running" || job.RetryCount != 1 {
		t.Fatalf("retried job state/count = %q/%d, want running/1", job.State, job.RetryCount)
	}
}

func TestOnlyFinishedTransferJobsCanBeRemoved(t *testing.T) {
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "remove-transfer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	queries := dbqueries.New(db)
	for _, accountID := range []string{"source", "destination"} {
		if err := queries.UpsertDriveAccount(context.Background(), dbqueries.UpsertDriveAccountParams{
			ID: accountID, GoogleAccountID: "google-" + accountID, Email: accountID + "@example.test",
			RefreshTokenCiphertext: []byte{1}, RefreshTokenNonce: make([]byte, 12),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"running-job", "done-job"} {
		if err := queries.CreateTransferJob(context.Background(), dbqueries.CreateTransferJobParams{
			ID: id, SourceAccountID: "source", DestinationAccountID: "destination", SourceFileID: "file-1", Operation: "copy",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if claimed, err := queries.ClaimTransferJob(context.Background(), "running-job"); err != nil || claimed != 1 {
		t.Fatalf("claim active job: claimed=%d err=%v", claimed, err)
	}
	if claimed, err := queries.ClaimTransferJob(context.Background(), "done-job"); err != nil || claimed != 1 {
		t.Fatalf("claim done job: claimed=%d err=%v", claimed, err)
	}
	if err := queries.CompleteTransferJob(context.Background(), dbqueries.CompleteTransferJobParams{DestinationFileID: sql.NullString{String: "copy-1", Valid: true}, ID: "done-job"}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := queries.DeleteFinishedTransferJob(context.Background(), "running-job"); err != nil || deleted != 0 {
		t.Fatalf("remove active job: deleted=%d err=%v, want 0", deleted, err)
	}
	if deleted, err := queries.DeleteFinishedTransferJob(context.Background(), "done-job"); err != nil || deleted != 1 {
		t.Fatalf("remove completed job: deleted=%d err=%v, want 1", deleted, err)
	}
}

func TestMigrateRollsBackFailedMigration(t *testing.T) {
	db, err := sql.Open("sqlite", "file::memory:?cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	migrationDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(migrationDir, "001_broken.sql"), []byte("CREATE TABLE partial_table (id INTEGER); INVALID SQL;"), 0600); err != nil {
		t.Fatal(err)
	}
	err = migrate(context.Background(), db, os.DirFS(migrationDir))
	if err == nil {
		t.Fatal("expected the migration to fail")
	}
	var exists int
	if queryErr := db.QueryRow("SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'partial_table')").Scan(&exists); queryErr != nil {
		t.Fatal(queryErr)
	}
	if exists != 0 {
		t.Fatal("failed migration left a partially-created table")
	}
}

func assertMigrationState(t *testing.T, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("expected four applied migrations, got %d", count)

	}
	var version string
	if err := db.QueryRow("SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "004" {
		t.Fatalf("expected latest migration 004, got %s", version)
	}
	var settingsCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM app_settings").Scan(&settingsCount); err != nil {
		t.Fatal(err)
	}
	if settingsCount != 1 {
		t.Fatalf("expected one settings row, got %d", settingsCount)
	}
}
