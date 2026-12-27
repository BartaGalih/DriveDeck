package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database/dbqueries"
	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
)

func TestDriveCallbackPersistsEncryptedAccountAndReconnects(t *testing.T) {
	application := testServer(t)
	t.Cleanup(func() { application.Close() })
	application.config.GoogleOAuth = &config.GoogleOAuth{
		ClientID: "test-client", ClientSecret: "test-client-secret",
		RedirectURI: "https://drive.example.com/api/v1/drive/accounts/connect/callback",
	}
	application.config.TokenEncryptionKey = [32]byte{12, 34, 56}
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	const (
		googleID     = "test-google-id"
		accessToken  = "fake-google-access-token"
		refreshToken = "fake-google-refresh-token"
		code         = "fake-google-auth-code"
	)
	var email = "owner@example.test"
	quota := `{"usage":"123","limit":"456"}`
	upstreamFailure := ""
	client := &http.Client{Transport: googleTestTransport(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Host + request.URL.Path {
		case "oauth2.googleapis.com/token":
			if err := request.ParseForm(); err != nil {
				t.Fatal(err)
			}
			if request.Method != http.MethodPost || request.Form.Get("code") != code || request.Form.Get("redirect_uri") != application.config.GoogleOAuth.RedirectURI {
				t.Error("unexpected OAuth exchange request")
			}
			if upstreamFailure == "exchange" {
				return googleTestResponse(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"`+refreshToken+`"}`), nil
			}
			issuedRefresh := refreshToken
			if upstreamFailure == "missing refresh token" {
				issuedRefresh = ""
			}
			return googleTestResponse(http.StatusOK, `{"access_token":"`+accessToken+`","refresh_token":"`+issuedRefresh+`","token_type":"Bearer"}`), nil
		case "www.googleapis.com/drive/v3/about":
			if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer "+accessToken || request.URL.Query().Get("fields") != "user(permissionId,emailAddress),storageQuota(usage,limit)" {
				t.Error("unexpected Drive account details request")
			}
			if upstreamFailure != "" {
				if upstreamFailure != "profile" {
					t.Error("Drive was called after an unsuccessful exchange")
				}
				return googleTestResponse(http.StatusForbidden, `{"error":{"message":"`+accessToken+`"}}`), nil
			}
			return googleTestResponse(http.StatusOK, `{"user":{"permissionId":"`+googleID+`","emailAddress":"`+email+`"},"storageQuota":`+quota+`}`), nil
		default:
			t.Fatal("unexpected Google endpoint")
			return nil, nil
		}
	})}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, client)
	sessionToken, session, err := application.store.Login(ctx, "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := application.Handler()
	callback := func() *httptest.ResponseRecorder {
		t.Helper()
		state, _, err := application.store.CreateOAuthState(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		query := url.Values{"code": {code}, "state": {state}}
		request := httptest.NewRequest(http.MethodGet, "/api/v1/drive/accounts/connect/callback?"+query.Encode(), nil).WithContext(ctx)
		request.AddCookie(&http.Cookie{Name: "drivedeck_session", Value: sessionToken})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		for _, secret := range []string{code, state, accessToken, refreshToken, application.config.GoogleOAuth.ClientSecret} {
			if strings.Contains(response.Body.String(), secret) || strings.Contains(response.Header().Get("Location"), secret) || strings.Contains(logs.String(), secret) {
				t.Fatal("OAuth data leaked to a response or log")
			}
		}
		return response
	}
	queries := dbqueries.New(application.db)
	loadAccount := func() dbqueries.DriveAccount {
		t.Helper()
		accounts, err := queries.ListDriveAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(accounts) != 1 {
			t.Fatalf("expected one account, got %d", len(accounts))
		}
		account, err := queries.GetDriveAccount(ctx, accounts[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	if response := callback(); response.Code != http.StatusFound || response.Header().Get("Location") != "/?oauth=authorized" {
		t.Fatalf("unexpected connect status: %d", response.Code)
	}
	initial := loadAccount()
	if initial.GoogleAccountID != googleID || initial.Email != email || initial.Status != "connected" ||
		initial.StorageUsedBytes != (sql.NullInt64{Int64: 123, Valid: true}) || initial.StorageLimitBytes != (sql.NullInt64{Int64: 456, Valid: true}) {
		t.Fatal("account details or quota were not saved")
	}
	if _, err := application.db.ExecContext(ctx, `UPDATE drive_accounts SET status = 'reconnect_required', status_message = 'Reconnect'`); err != nil {
		t.Fatal(err)
	}
	email = "updated@example.test"
	quota = `{"usage":"0"}`
	if response := callback(); response.Code != http.StatusFound {
		t.Fatalf("unexpected reconnect status: %d", response.Code)
	}
	reconnected := loadAccount()
	if reconnected.ID != initial.ID || reconnected.Email != email || reconnected.Status != "connected" || reconnected.StatusMessage.Valid ||
		reconnected.StorageUsedBytes != (sql.NullInt64{Valid: true}) || reconnected.StorageLimitBytes.Valid {
		t.Fatal("reconnect did not update the existing account and quota")
	}
	if bytes.Equal(initial.RefreshTokenNonce, reconnected.RefreshTokenNonce) || bytes.Equal(initial.RefreshTokenCiphertext, reconnected.RefreshTokenCiphertext) {
		t.Fatal("reconnect reused the refresh token nonce or ciphertext")
	}
	block, err := aes.NewCipher(application.config.TokenEncryptionKey[:])
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []dbqueries.DriveAccount{initial, reconnected} {
		if len(account.RefreshTokenNonce) != gcm.NonceSize() {
			t.Fatal("invalid nonce size")
		}
		plaintext, err := gcm.Open(nil, account.RefreshTokenNonce, account.RefreshTokenCiphertext, []byte(googleID))
		if err != nil || string(plaintext) != refreshToken {
			t.Fatal("refresh token did not decrypt correctly")
		}
	}
	for _, failure := range []struct{ upstream, code string }{
		{"exchange", "oauth_exchange_failed"}, {"missing refresh token", "oauth_exchange_failed"}, {"profile", "drive_profile_failed"},
	} {
		upstreamFailure = failure.upstream
		response := callback()
		var result struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusBadGateway || result.Code != failure.code {
			t.Fatalf("unexpected response for %s: HTTP %d, code %q", failure.upstream, response.Code, result.Code)
		}
		if account := loadAccount(); !bytes.Equal(account.RefreshTokenCiphertext, reconnected.RefreshTokenCiphertext) {
			t.Fatal("failed connection replaced the saved credential")
		}
	}
	snapshot, err := os.ReadFile(application.config.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{code, accessToken, refreshToken, application.config.GoogleOAuth.ClientSecret} {
		if bytes.Contains(snapshot, []byte(secret)) {
			t.Fatal("Google credential was stored in plaintext")
		}
	}
}

func TestMilestoneTwoAcceptanceLoginConnectAndListFiles(t *testing.T) {
	application := testServer(t)
	t.Cleanup(func() { application.Close() })
	application.config.GoogleOAuth = &config.GoogleOAuth{
		ClientID: "test-client", ClientSecret: "test-client-secret",
		RedirectURI: "https://drive.example.test/api/v1/drive/accounts/connect/callback",
	}
	application.config.TokenEncryptionKey = [32]byte{6, 5, 4, 3}
	const (
		clientSecret      = "google-client-secret-never-returned"
		refreshToken      = "google-refresh-token-never-returned"
		accessToken       = "google-access-token-never-returned"
		authorizationCode = "google-code-never-returned"
	)
	application.config.GoogleOAuth.ClientSecret = clientSecret
	upstream := googleTestTransport(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Host + request.URL.Path {
		case "oauth2.googleapis.com/token":
			if err := request.ParseForm(); err != nil {
				t.Fatal(err)
			}
			switch request.Form.Get("grant_type") {
			case "authorization_code":
				if request.Form.Get("code") != authorizationCode {
					t.Error("callback token exchange used the wrong authorization code")
				}
			case "refresh_token":
				if request.Form.Get("refresh_token") != refreshToken {
					t.Error("Drive client used the wrong saved refresh token")
				}
			default:
				t.Errorf("unexpected OAuth grant type %q", request.Form.Get("grant_type"))
			}
			return googleTestResponse(http.StatusOK, `{"access_token":"`+accessToken+`","refresh_token":"`+refreshToken+`","token_type":"Bearer","expires_in":3600}`), nil
		case "www.googleapis.com/drive/v3/about":
			if request.Header.Get("Authorization") != "Bearer "+accessToken {
				t.Error("account profile request did not use the exchanged token")
			}
			return googleTestResponse(http.StatusOK, `{"user":{"permissionId":"stable-owner-id","emailAddress":"owner@example.test"},"storageQuota":{"usage":"2048","limit":"8192"}}`), nil
		case "www.googleapis.com/drive/v3/files":
			if request.Header.Get("Authorization") != "Bearer "+accessToken {
				t.Error("file listing did not use the connected account token")
			}
			if request.URL.Query().Get("q") != "trashed = false and 'root' in parents" {
				t.Error("root listing query was not scoped to Drive root")
			}
			return googleTestResponse(http.StatusOK, `{"files":[{"id":"drive-file-1","name":"Quarterly report.pdf","mimeType":"application/pdf","size":"2048","modifiedTime":"2026-12-01T12:00:00Z"}]}`), nil
		default:
			t.Errorf("unexpected outbound URL: %s", request.URL.Redacted())
			return googleTestResponse(http.StatusNotFound, `{}`), nil
		}
	})
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: upstream})
	sessionToken, session, err := application.store.Login(ctx, "initial secure password", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := application.Handler()
	loginRequest := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	loginRequest.AddCookie(&http.Cookie{Name: "drivedeck_session", Value: sessionToken})
	loginResponse := httptest.NewRecorder()
	handler.ServeHTTP(loginResponse, loginRequest)
	if loginResponse.Code != http.StatusOK || !strings.Contains(loginResponse.Body.String(), `"authenticated":true`) {
		t.Fatal("owner session could not be resumed")
	}

	state, _, err := application.store.CreateOAuthState(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	callbackQuery := url.Values{"state": {state}, "code": {authorizationCode}}
	callbackRequest := httptest.NewRequest(http.MethodGet, "/api/v1/drive/accounts/connect/callback?"+callbackQuery.Encode(), nil).WithContext(ctx)
	callbackRequest.AddCookie(&http.Cookie{Name: "drivedeck_session", Value: sessionToken})
	callbackResponse := httptest.NewRecorder()
	handler.ServeHTTP(callbackResponse, callbackRequest)
	if callbackResponse.Code != http.StatusFound || callbackResponse.Header().Get("Location") != "/?oauth=authorized" {
		t.Fatalf("OAuth connection failed: %d", callbackResponse.Code)
	}
	for _, secret := range []string{authorizationCode, clientSecret, refreshToken, accessToken, state} {
		if strings.Contains(callbackResponse.Body.String(), secret) || strings.Contains(callbackResponse.Header().Get("Location"), secret) {
			t.Fatal("OAuth secret was returned to the browser")
		}
	}

	accountsRequest := httptest.NewRequest(http.MethodGet, "/api/v1/drive/accounts", nil)
	accountsRequest.AddCookie(&http.Cookie{Name: "drivedeck_session", Value: sessionToken})
	accountsResponse := httptest.NewRecorder()
	handler.ServeHTTP(accountsResponse, accountsRequest)
	if accountsResponse.Code != http.StatusOK || !strings.Contains(accountsResponse.Body.String(), "owner@example.test") {
		t.Fatal("connected account is not available to the owner")
	}
	for _, secret := range []string{clientSecret, refreshToken, accessToken} {
		if strings.Contains(accountsResponse.Body.String(), secret) {
			t.Fatal("account API exposed a Google credential")
		}
	}

	filesRequest := httptest.NewRequest(http.MethodGet, "/api/v1/drive/accounts/"+extractAccountID(t, application)+"/files?pageSize=10", nil).WithContext(ctx)
	filesRequest.AddCookie(&http.Cookie{Name: "drivedeck_session", Value: sessionToken})
	filesResponse := httptest.NewRecorder()
	handler.ServeHTTP(filesResponse, filesRequest)
	if filesResponse.Code != http.StatusOK || !strings.Contains(filesResponse.Body.String(), "Quarterly report.pdf") {
		t.Fatalf("connected account file listing failed: %d", filesResponse.Code)
	}
	for _, secret := range []string{authorizationCode, clientSecret, refreshToken, accessToken, state} {
		if strings.Contains(filesResponse.Body.String(), secret) {
			t.Fatal("file API exposed an OAuth credential")
		}
	}
}

func TestDriveErrorClassificationUsesSafeReasons(t *testing.T) {
	for _, test := range []struct {
		status int
		reason string
		want   error
	}{
		{http.StatusForbidden, "userRateLimitExceeded", errDriveRateLimited},
		{http.StatusForbidden, "rateLimitExceeded", errDriveRateLimited},
		{http.StatusForbidden, "insufficientPermissions", errDriveReconnect},
		{http.StatusUnauthorized, "", errDriveReconnect},
		{http.StatusForbidden, "accessNotConfigured", errDriveAPIDisabled},
		{http.StatusInternalServerError, "backendError", errDriveUnavailable},
	} {
		actual := classifyDriveAPIError(&googleapi.Error{Code: test.status, Errors: []googleapi.ErrorItem{{Reason: test.reason}}})
		if actual != test.want {
			t.Errorf("status %d reason %q classified as %v, want %v", test.status, test.reason, actual, test.want)
		}
	}
}

func extractAccountID(t *testing.T, application *Server) string {
	t.Helper()
	accounts, err := dbqueries.New(application.db).ListDriveAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 {
		t.Fatalf("expected one connected account, got %d", len(accounts))
	}
	return accounts[0].ID
}

type googleTestTransport func(*http.Request) (*http.Response, error)

func (transport googleTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func googleTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)),
	}
}
