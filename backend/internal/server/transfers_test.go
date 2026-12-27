package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database/dbqueries"
	"golang.org/x/oauth2"
	"google.golang.org/api/drive/v3"
)

func TestTransferMoveVerifiesBeforeTrashingAndRemovesPermission(t *testing.T) {
	for _, test := range []struct {
		name                   string
		destinationSz          string
		permissionCleanupFails bool
		wantErr                bool
		wantTrashed            bool
	}{
		{name: "verified copy", destinationSz: "10", wantTrashed: true},
		{name: "verification failure", destinationSz: "11", wantErr: true},
		{name: "permission cleanup failure", destinationSz: "10", permissionCleanupFails: true, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := testServer(t)
			defer server.Close()
			server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client", ClientSecret: "secret", RedirectURI: "https://drive.example.test/api/v1/drive/accounts/connect/callback"}
			server.config.TokenEncryptionKey = [32]byte{7, 8, 9}
			queries := dbqueries.New(server.db)
			for _, account := range []struct{ id, googleID, email string }{
				{"source", "google-source", "source@example.test"},
				{"destination", "google-destination", "destination@example.test"},
			} {
				ciphertext, nonce, err := encryptDriveRefreshToken(server.config.TokenEncryptionKey, account.googleID, "refresh-token")
				if err != nil {
					t.Fatal(err)
				}
				if err := queries.UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{ID: account.id, GoogleAccountID: account.googleID, Email: account.email, RefreshTokenCiphertext: ciphertext, RefreshTokenNonce: nonce}); err != nil {
					t.Fatal(err)
				}
			}
			job := dbqueries.TransferJob{ID: "job-1", SourceAccountID: "source", DestinationAccountID: "destination", SourceFileID: "file-1", SourceFileName: "report.txt", Operation: "move", State: "running"}
			if err := queries.CreateTransferJob(t.Context(), dbqueries.CreateTransferJobParams{ID: job.ID, SourceAccountID: job.SourceAccountID, DestinationAccountID: job.DestinationAccountID, SourceFileID: job.SourceFileID, SourceFileName: job.SourceFileName, Operation: job.Operation}); err != nil {
				t.Fatal(err)
			}
			if claimed, err := queries.ClaimTransferJob(t.Context(), job.ID); err != nil || claimed != 1 {
				t.Fatalf("claim test job: claimed=%d err=%v", claimed, err)
			}

			permissionRemoved, sourceTrashed := false, false
			upstream := googleTestTransport(func(request *http.Request) (*http.Response, error) {
				if request.URL.Host == "oauth2.googleapis.com" && request.URL.Path == "/token" {
					return googleTestResponse(http.StatusOK, `{"access_token":"drive-access","token_type":"Bearer","expires_in":3600}`), nil
				}
				if request.URL.Host != "www.googleapis.com" {
					t.Errorf("unexpected Drive host %q", request.URL.Host)
					return googleTestResponse(http.StatusBadGateway, `{}`), nil
				}
				switch {
				case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files/file-1":
					return googleTestResponse(http.StatusOK, `{"id":"file-1","name":"report.txt","mimeType":"text/plain","size":"10","md5Checksum":"abc"}`), nil
				case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files/copy-1":
					return googleTestResponse(http.StatusOK, `{"id":"copy-1","name":"report.txt","mimeType":"text/plain","size":"`+test.destinationSz+`","md5Checksum":"abc"}`), nil
				case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files":
					return googleTestResponse(http.StatusOK, `{"files":[]}`), nil
				case request.Method == http.MethodPost && request.URL.Path == "/drive/v3/files/file-1/permissions":
					return googleTestResponse(http.StatusOK, `{"id":"permission-1"}`), nil
				case request.Method == http.MethodPost && request.URL.Path == "/drive/v3/files/file-1/copy":
					return googleTestResponse(http.StatusOK, `{"id":"copy-1","name":"report.txt","mimeType":"text/plain","size":"10","md5Checksum":"abc"}`), nil
				case request.Method == http.MethodDelete && request.URL.Path == "/drive/v3/files/file-1/permissions/permission-1":
					if test.permissionCleanupFails {
						return googleTestResponse(http.StatusInternalServerError, `{"error":{"code":500}}`), nil
					}
					permissionRemoved = true
					return googleTestResponse(http.StatusNoContent, ``), nil
				case request.Method == http.MethodPatch && request.URL.Path == "/drive/v3/files/file-1":
					sourceTrashed = true
					return googleTestResponse(http.StatusOK, `{"id":"file-1","trashed":true}`), nil
				default:
					t.Errorf("unexpected Drive request %s %s", request.Method, request.URL.Path)
					return googleTestResponse(http.StatusNotFound, `{}`), nil
				}
			})
			ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: upstream})
			err := server.executeTransfer(ctx, job)
			if (err != nil) != test.wantErr {
				t.Fatalf("executeTransfer error = %v, wantErr %t", err, test.wantErr)
			}
			if sourceTrashed != test.wantTrashed {
				t.Fatalf("source trashed = %t, want %t", sourceTrashed, test.wantTrashed)
			}
			if !permissionRemoved {
				if !test.permissionCleanupFails {
					t.Fatal("temporary source permission was not removed")
				}
				persisted, err := queries.GetTransferJob(t.Context(), job.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !persisted.TemporaryPermissionID.Valid || persisted.TemporaryPermissionID.String != "permission-1" {
					t.Fatal("temporary permission ID was not persisted for cleanup retry")
				}
			}
		})
	}
}

func TestRecoverInterruptedTransferJobsResetsRunningJobs(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	queries := dbqueries.New(server.db)
	for _, accountID := range []string{"source", "destination"} {
		if err := queries.UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{ID: accountID, GoogleAccountID: "google-" + accountID, Email: accountID + "@example.test", RefreshTokenCiphertext: []byte{1}, RefreshTokenNonce: make([]byte, 12)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := queries.CreateTransferJob(t.Context(), dbqueries.CreateTransferJobParams{ID: "restart-job", SourceAccountID: "source", DestinationAccountID: "destination", SourceFileID: "file-1", Operation: "copy"}); err != nil {
		t.Fatal(err)
	}
	if claimed, err := queries.ClaimTransferJob(t.Context(), "restart-job"); err != nil || claimed != 1 {
		t.Fatalf("claim job: claimed=%d err=%v", claimed, err)
	}
	if err := queries.RecoverInterruptedTransferJobs(t.Context()); err != nil {
		t.Fatal(err)
	}
	job, err := queries.GetTransferJob(t.Context(), "restart-job")
	if err != nil {
		t.Fatal(err)
	}
	if job.State != "pending" {
		t.Fatalf("recovered job state = %q, want pending", job.State)
	}
	if job.ErrorMessage.String == "" || !job.ErrorMessage.Valid {
		t.Fatal("recovery did not record an interruption message")
	}
}

func TestVerifyTransferFileAllowsUnavailableDestinationSize(t *testing.T) {
	source := &drive.File{Id: "source", Name: "report.txt", MimeType: "text/plain", Size: 10, Md5Checksum: "abc"}
	destination := &drive.File{Id: "copy", Name: "report.txt", MimeType: "text/plain", Md5Checksum: "abc"}
	if err := verifyTransferFile(source, destination); err != nil {
		t.Fatalf("verifyTransferFile with omitted Drive size: %v", err)
	}
}

func TestVerifyTransferFileUsesMetadataForGoogleNativeFiles(t *testing.T) {
	source := &drive.File{Id: "source", Name: "Notes", MimeType: "application/vnd.google-apps.document", Size: 1200}
	destination := &drive.File{Id: "copy", Name: "Notes", MimeType: "application/vnd.google-apps.document", Size: 1600}
	if err := verifyTransferFile(source, destination); err != nil {
		t.Fatalf("verifyTransferFile for Google-native file: %v", err)
	}
}

func TestTransferFallsBackToStreamingWhenDriveCopyFails(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client", ClientSecret: "secret", RedirectURI: "https://drive.example.test/api/v1/drive/accounts/connect/callback"}
	server.config.TokenEncryptionKey = [32]byte{4, 5, 6}
	queries := dbqueries.New(server.db)
	for _, account := range []struct{ id, googleID, email string }{
		{"source", "google-source", "source@example.test"},
		{"destination", "google-destination", "destination@example.test"},
	} {
		ciphertext, nonce, err := encryptDriveRefreshToken(server.config.TokenEncryptionKey, account.googleID, "refresh-token")
		if err != nil {
			t.Fatal(err)
		}
		if err := queries.UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{ID: account.id, GoogleAccountID: account.googleID, Email: account.email, RefreshTokenCiphertext: ciphertext, RefreshTokenNonce: nonce}); err != nil {
			t.Fatal(err)
		}
	}
	job := dbqueries.TransferJob{ID: "fallback-job", SourceAccountID: "source", DestinationAccountID: "destination", SourceFileID: "file-1", SourceFileName: "report.txt", Operation: "copy"}
	if err := queries.CreateTransferJob(t.Context(), dbqueries.CreateTransferJobParams{ID: job.ID, SourceAccountID: job.SourceAccountID, DestinationAccountID: job.DestinationAccountID, SourceFileID: job.SourceFileID, SourceFileName: job.SourceFileName, Operation: job.Operation}); err != nil {
		t.Fatal(err)
	}
	if claimed, err := queries.ClaimTransferJob(t.Context(), job.ID); err != nil || claimed != 1 {
		t.Fatalf("claim transfer job: claimed=%d err=%v", claimed, err)
	}
	uploadedContent := false
	upstream := googleTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "oauth2.googleapis.com" && request.URL.Path == "/token" {
			return googleTestResponse(http.StatusOK, `{"access_token":"drive-access","token_type":"Bearer","expires_in":3600}`), nil
		}
		if request.URL.Host != "www.googleapis.com" {
			t.Errorf("unexpected Drive host %q", request.URL.Host)
			return googleTestResponse(http.StatusBadGateway, `{}`), nil
		}
		switch {
		case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files/file-1" && request.URL.Query().Get("alt") != "media":
			return googleTestResponse(http.StatusOK, `{"id":"file-1","name":"report.txt","mimeType":"text/plain","size":"12","md5Checksum":"abc"}`), nil
		case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files/file-1" && request.URL.Query().Get("alt") == "media":
			response := googleTestResponse(http.StatusOK, "file-content")
			response.Header.Set("Content-Type", "text/plain")
			return response, nil
		case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files":
			return googleTestResponse(http.StatusOK, `{"files":[]}`), nil
		case request.Method == http.MethodPost && request.URL.Path == "/drive/v3/files/file-1/permissions":
			return googleTestResponse(http.StatusOK, `{"id":"permission-1"}`), nil
		case request.Method == http.MethodPost && request.URL.Path == "/drive/v3/files/file-1/copy":
			return googleTestResponse(http.StatusForbidden, `{"error":{"code":403,"message":"copy unavailable"}}`), nil
		case request.Method == http.MethodDelete && request.URL.Path == "/drive/v3/files/file-1/permissions/permission-1":
			return googleTestResponse(http.StatusNoContent, ``), nil
		case request.Method == http.MethodPost && request.URL.Path == "/upload/drive/v3/files":
			body, err := io.ReadAll(request.Body)
			if err != nil {
				t.Fatal(err)
			}
			uploadedContent = bytes.Contains(body, []byte("file-content"))
			return googleTestResponse(http.StatusOK, `{"id":"copy-1","name":"report.txt","mimeType":"text/plain","size":"12","md5Checksum":"abc"}`), nil
		case request.Method == http.MethodGet && request.URL.Path == "/drive/v3/files/copy-1":
			return googleTestResponse(http.StatusOK, `{"id":"copy-1","name":"report.txt","mimeType":"text/plain","size":"12","md5Checksum":"abc"}`), nil
		default:
			t.Errorf("unexpected Drive request %s %s", request.Method, request.URL.String())
			return googleTestResponse(http.StatusNotFound, `{}`), nil
		}
	})
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: upstream})
	if err := server.executeTransfer(ctx, job); err != nil {
		t.Fatalf("executeTransfer fallback: %v", err)
	}
	if !uploadedContent {
		t.Fatal("streaming fallback did not upload source content")
	}
	completed, err := queries.GetTransferJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.State != "done" || !completed.DestinationFileID.Valid || completed.DestinationFileID.String != "copy-1" {
		t.Fatalf("streaming fallback job result = state %q, destination %q", completed.State, completed.DestinationFileID.String)
	}
}

func TestCreateTransferJobRejectsSameAccount(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	client := newClient(t, server.Handler())
	login := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	login.Body.Close()
	csrfResponse := doJSON(t, client, http.MethodGet, "/api/v1/auth/csrf", "", nil)
	var csrf struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(csrfResponse.Body).Decode(&csrf); err != nil {
		t.Fatal(err)
	}
	csrfResponse.Body.Close()
	response := doJSON(t, client, http.MethodPost, "/api/v1/drive/transfers", `{"sourceAccountId":"same","destinationAccountId":"same","sourceFileId":"file","operation":"copy"}`, map[string]string{"X-CSRF-Token": csrf.Token})
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("same-account transfer status = %d, want 400", response.StatusCode)
	}
}
