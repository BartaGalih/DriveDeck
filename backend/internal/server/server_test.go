package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database/dbqueries"
	"golang.org/x/oauth2"
)

func TestSafePreviewTypeBlocksActiveContent(t *testing.T) {
	for _, test := range []struct {
		contentType string
		want        bool
	}{
		{"image/png", true}, {"application/pdf", true}, {"text/plain; charset=utf-8", true},
		{"audio/mpeg", true}, {"video/mp4", true}, {"text/html", false}, {"image/svg+xml", false},
		{"application/xhtml+xml", false}, {"application/octet-stream", false}, {"bad/type/extra", false},
	} {
		if got := safePreviewType(test.contentType); got != test.want {
			t.Errorf("safePreviewType(%q) = %t, want %t", test.contentType, got, test.want)
		}
	}
}

func TestDriveFileActionsStreamRenameTrashAndUpload(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://drive.example.test/api/v1/drive/accounts/connect/callback"}
	server.config.TokenEncryptionKey = [32]byte{2, 3, 4, 5}
	const accountID = "11111111-1111-4111-8111-111111111111"
	ciphertext, nonce, err := encryptDriveRefreshToken(server.config.TokenEncryptionKey, "google-id", "refresh-secret")
	if err != nil {
		t.Fatal(err)
	}
	queries := dbqueries.New(server.db)
	if err := queries.UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{ID: accountID, GoogleAccountID: "google-id", Email: "owner@example.test", RefreshTokenCiphertext: ciphertext, RefreshTokenNonce: nonce}); err != nil {
		t.Fatal(err)
	}
	var currentName = "report.txt"
	var trashed bool
	var rangeSeen string
	var uploadedBytes []byte
	var movedTo string
	upstream := googleTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "oauth2.googleapis.com" && request.URL.Path == "/token" {
			return googleTestResponse(http.StatusOK, `{"access_token":"drive-access","token_type":"Bearer","expires_in":3600}`), nil
		}
		if request.URL.Host != "www.googleapis.com" {
			t.Errorf("unexpected host %q", request.URL.Host)
			return googleTestResponse(404, `{}`), nil
		}
		switch {
		case request.URL.Path == "/upload/drive/v3/files" && request.Method == http.MethodPost && request.Header.Get("Content-Range") == "":
			response := googleTestResponse(http.StatusOK, "")
			response.Header.Set("Location", "https://www.googleapis.com/upload/drive/v3/files?upload_id=test-upload")
			return response, nil
		case request.URL.Path == "/upload/drive/v3/files" && request.Method == http.MethodPost && request.Header.Get("Content-Range") != "":
			body, readErr := io.ReadAll(request.Body)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Contains(body, []byte("file-content")) {
				t.Error("resumable upload omitted file contents")
			}
			uploadedBytes = body
			return googleTestResponse(http.StatusOK, `{"id":"uploaded","name":"new.txt","mimeType":"text/plain","size":"12","modifiedTime":"2026-12-01T00:00:00Z"}`), nil
		case request.URL.Path == "/drive/v3/files" && request.Method == http.MethodPost:
			body, readErr := io.ReadAll(request.Body)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Contains(body, []byte(`"application/vnd.google-apps.folder"`)) || !bytes.Contains(body, []byte(`"name":"New folder"`)) {
				t.Errorf("folder create payload is invalid: %s", body)
			}
			return googleTestResponse(http.StatusOK, `{"id":"folder-new","name":"New folder","mimeType":"application/vnd.google-apps.folder","parents":["root"],"modifiedTime":"2026-12-01T00:00:00Z"}`), nil
		case request.URL.Path == "/drive/v3/files/file-1" && request.Method == http.MethodGet:
			if request.URL.Query().Get("alt") == "media" {
				rangeSeen = request.Header.Get("Range")
				response := googleTestResponse(http.StatusPartialContent, "range-data")
				response.Header.Set("Content-Type", "text/plain")
				response.Header.Set("Content-Range", "bytes 2-11/12")
				response.Header.Set("Accept-Ranges", "bytes")
				return response, nil
			}
			return googleTestResponse(http.StatusOK, `{"id":"file-1","name":"report.txt","mimeType":"text/plain","size":"12","parents":["root"]}`), nil
		case request.URL.Path == "/drive/v3/files/folder-1" && request.Method == http.MethodGet:
			return googleTestResponse(http.StatusOK, `{"id":"folder-1","mimeType":"application/vnd.google-apps.folder","parents":["root"]}`), nil
		case request.URL.Path == "/drive/v3/files/desc-folder" && request.Method == http.MethodGet:
			return googleTestResponse(http.StatusOK, `{"id":"desc-folder","mimeType":"application/vnd.google-apps.folder","parents":["file-1"]}`), nil
		case request.URL.Path == "/drive/v3/files/root" && request.Method == http.MethodGet:
			return googleTestResponse(http.StatusOK, `{"id":"root","mimeType":"application/vnd.google-apps.folder","parents":[]}`), nil
		case request.URL.Path == "/drive/v3/files/html-file" && request.Method == http.MethodGet:
			return googleTestResponse(http.StatusOK, `{"id":"html-file","name":"unsafe.html","mimeType":"text/html","size":"20"}`), nil
		case request.URL.Path == "/drive/v3/files/native-file" && request.Method == http.MethodGet:
			return googleTestResponse(http.StatusOK, `{"id":"native-file","name":"notes","mimeType":"application/vnd.google-apps.document"}`), nil
		case request.URL.Path == "/drive/v3/files/native-file/export" && request.Method == http.MethodGet:
			if request.URL.Query().Get("mimeType") != "application/pdf" || request.URL.Query().Get("alt") != "media" {
				t.Error("Google-native preview was not exported as PDF")
			}
			response := googleTestResponse(http.StatusOK, "%PDF-1.7 fake")
			response.Header.Set("Content-Type", "application/pdf")
			return response, nil
		case request.URL.Path == "/drive/v3/files/file-1" && request.Method == http.MethodPatch:
			body, readErr := io.ReadAll(request.Body)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if bytes.Contains(body, []byte(`"name"`)) {
				currentName = "renamed.txt"
			}
			if bytes.Contains(body, []byte(`"trashed":true`)) {
				trashed = true
			}
			if bytes.Contains(body, []byte(`"trashed":false`)) {
				trashed = false
			}
			if parent := request.URL.Query().Get("addParents"); parent != "" {
				movedTo = parent
			}
			return googleTestResponse(http.StatusOK, fmt.Sprintf(`{"id":"file-1","name":%q,"mimeType":"text/plain","size":"12","modifiedTime":"2026-12-01T00:00:00Z","trashed":%t}`, currentName, trashed)), nil
		default:
			t.Errorf("unexpected Drive request %s %s", request.Method, request.URL.String())
			return googleTestResponse(404, `{}`), nil
		}
	})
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
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: upstream})
	requestWithContext := func(method, path, body string, headers map[string]string) *http.Request {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, "http://drivedeck.test"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		return request
	}
	streamRequest := requestWithContext(http.MethodGet, "/api/v1/drive/accounts/"+accountID+"/files/file-1/content", "", map[string]string{"Range": "bytes=2-11"})
	streamResponse, err := client.Do(streamRequest)
	if err != nil {
		t.Fatal(err)
	}
	streamBody, err := io.ReadAll(streamResponse.Body)
	streamResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if streamResponse.StatusCode != http.StatusPartialContent || string(streamBody) != "range-data" || rangeSeen != "bytes=2-11" || streamResponse.Header.Get("Content-Range") != "bytes 2-11/12" {
		t.Fatal("range download did not preserve range semantics")
	}
	unsafePreview := requestWithContext(http.MethodGet, "/api/v1/drive/accounts/"+accountID+"/files/html-file/content?preview=true", "", nil)
	unsafeResponse, err := client.Do(unsafePreview)
	if err != nil {
		t.Fatal(err)
	}
	unsafeResponse.Body.Close()
	if unsafeResponse.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("unsafe HTML preview status %d", unsafeResponse.StatusCode)
	}
	nativePreview := requestWithContext(http.MethodGet, "/api/v1/drive/accounts/"+accountID+"/files/native-file/content?preview=true", "", nil)
	nativeResponse, err := client.Do(nativePreview)
	if err != nil {
		t.Fatal(err)
	}
	nativeBody, err := io.ReadAll(nativeResponse.Body)
	nativeResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if nativeResponse.StatusCode != http.StatusOK || nativeResponse.Header.Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(nativeBody, []byte("%PDF")) {
		t.Fatal("Google-native file preview was not exported as PDF")
	}

	renameRequest := requestWithContext(http.MethodPatch, "/api/v1/drive/accounts/"+accountID+"/files/file-1", `{"name":"renamed.txt"}`, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf.Token})
	rename, err := client.Do(renameRequest)
	if err != nil {
		t.Fatal(err)
	}
	if rename.StatusCode != http.StatusOK {
		t.Fatalf("rename status %d", rename.StatusCode)
	}
	rename.Body.Close()
	trashRequest := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files/file-1/trash", "", map[string]string{"X-CSRF-Token": csrf.Token})
	trash, err := client.Do(trashRequest)
	if err != nil {
		t.Fatal(err)
	}
	if trash.StatusCode != http.StatusOK || !trashed {
		t.Fatal("trash request failed")
	}
	trash.Body.Close()
	restoreRequest := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files/file-1/restore", "", map[string]string{"X-CSRF-Token": csrf.Token})
	restore, err := client.Do(restoreRequest)
	if err != nil {
		t.Fatal(err)
	}
	if restore.StatusCode != http.StatusOK || trashed {
		t.Fatal("restore request failed")
	}
	restore.Body.Close()
	moveRequest := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files/file-1/move", `{"parentId":"folder-1"}`, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf.Token})
	moveResponse, err := client.Do(moveRequest)
	if err != nil {
		t.Fatal(err)
	}
	moveResponse.Body.Close()
	if moveResponse.StatusCode != http.StatusOK || movedTo != "folder-1" {
		t.Fatal("same-account move failed")
	}
	selfMove := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files/file-1/move", `{"parentId":"file-1"}`, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf.Token})
	selfResponse, err := client.Do(selfMove)
	if err != nil {
		t.Fatal(err)
	}
	selfResponse.Body.Close()
	if selfResponse.StatusCode != http.StatusBadRequest {
		t.Fatal("self-move was not rejected")
	}
	descendantMove := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files/file-1/move", `{"parentId":"desc-folder"}`, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf.Token})
	descendantResponse, err := client.Do(descendantMove)
	if err != nil {
		t.Fatal(err)
	}
	descendantResponse.Body.Close()
	if descendantResponse.StatusCode != http.StatusBadRequest {
		t.Fatal("descendant move was not rejected")
	}

	var multipartBody bytes.Buffer
	multipartWriter := multipart.NewWriter(&multipartBody)
	part, err := multipartWriter.CreateFormFile("file", "new.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("file-content")); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	upload := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/files", multipartBody.String(), map[string]string{"Content-Type": multipartWriter.FormDataContentType(), "X-CSRF-Token": csrf.Token})
	uploadResponse, err := client.Do(upload)
	if err != nil {
		t.Fatal(err)
	}
	uploadResponse.Body.Close()
	if uploadResponse.StatusCode != http.StatusCreated || !bytes.Contains(uploadedBytes, []byte("file-content")) {
		t.Fatalf("resumable upload failed: status=%d uploadedBytes=%d", uploadResponse.StatusCode, len(uploadedBytes))
	}
	createFolder := requestWithContext(http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/folders", `{"name":"New folder","parentId":"root"}`, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": csrf.Token})
	folderResponse, err := client.Do(createFolder)
	if err != nil {
		t.Fatal(err)
	}
	var folderResult map[string]any
	if err := json.NewDecoder(folderResponse.Body).Decode(&folderResult); err != nil {
		t.Fatal(err)
	}
	folderResponse.Body.Close()
	if folderResponse.StatusCode != http.StatusCreated || folderResult["id"] != "folder-new" || folderResult["isFolder"] != true {
		t.Fatalf("folder create failed: status=%d body=%#v", folderResponse.StatusCode, folderResult)
	}
}

func testServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("DRIVEDECK_INITIAL_PASSWORD", "initial secure password")
	settings := config.Config{DatabasePath: filepath.Join(t.TempDir(), "server.db"), SecureCookies: false}
	server, err := New(context.Background(), settings)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func TestHandlerLoginSessionCSRFAndPasswordChange(t *testing.T) {
	server := testServer(t)
	client := newClient(t, server.Handler())
	response := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status: %d", response.StatusCode)
	}
	response.Body.Close()

	csrfResponse := doJSON(t, client, http.MethodGet, "/api/v1/auth/csrf", "", nil)
	if csrfResponse.StatusCode != http.StatusOK {
		t.Fatalf("csrf status: %d", csrfResponse.StatusCode)
	}
	var csrf struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(csrfResponse.Body).Decode(&csrf); err != nil {
		t.Fatal(err)
	}
	csrfResponse.Body.Close()
	if csrf.Token == "" {
		t.Fatal("missing CSRF token")
	}

	withoutCSRF := doJSON(t, client, http.MethodPost, "/api/v1/auth/password", `{"currentPassword":"initial secure password","newPassword":"new secure password"}`, nil)
	if withoutCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("missing CSRF status: %d", withoutCSRF.StatusCode)
	}
	withoutCSRF.Body.Close()
	changed := doJSON(t, client, http.MethodPost, "/api/v1/auth/password", `{"currentPassword":"initial secure password","newPassword":"new secure password"}`, map[string]string{"X-CSRF-Token": csrf.Token})
	if changed.StatusCode != http.StatusNoContent {
		t.Fatalf("change status: %d", changed.StatusCode)
	}
	changed.Body.Close()
	logout := doJSON(t, client, http.MethodPost, "/api/v1/auth/logout", "", map[string]string{"X-CSRF-Token": csrf.Token})
	if logout.StatusCode != http.StatusNoContent {
		t.Fatalf("logout status: %d", logout.StatusCode)
	}
	logout.Body.Close()
}

func TestHandlerLoginRateLimitAndSecureCookie(t *testing.T) {
	server := testServer(t)
	server.config.SecureCookies = true
	client := newClient(t, server.Handler())
	for attempt := 0; attempt < 5; attempt++ {
		response := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"wrong password"}`, nil)
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status: %d", attempt, response.StatusCode)
		}
		response.Body.Close()
	}
	limited := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	if limited.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("rate limit status: %d", limited.StatusCode)
	}
	limited.Body.Close()
}

func TestDriveConnectionCreatesAndConsumesOAuthState(t *testing.T) {
	server := testServer(t)
	server.config.GoogleOAuth = &config.GoogleOAuth{
		ClientID: "client-id", ClientSecret: "client-secret",
		RedirectURI:     "https://drive.example.com/api/v1/drive/accounts/connect/callback",
		ConsentAudience: "external", AppStatus: "production",
	}
	client := newClient(t, server.Handler())
	login := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	if login.StatusCode != http.StatusOK {
		t.Fatalf("login status: %d", login.StatusCode)
	}
	login.Body.Close()
	csrfResponse := doJSON(t, client, http.MethodGet, "/api/v1/auth/csrf", "", nil)
	var csrf struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(csrfResponse.Body).Decode(&csrf); err != nil {
		t.Fatal(err)
	}
	csrfResponse.Body.Close()
	start := doJSON(t, client, http.MethodPost, "/api/v1/drive/accounts/connect", "", map[string]string{"X-CSRF-Token": csrf.Token})
	if start.StatusCode != http.StatusOK {
		t.Fatalf("connect status: %d", start.StatusCode)
	}
	var payload struct {
		AuthorizationURL string `json:"authorizationUrl"`
	}
	if err := json.NewDecoder(start.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	parsed, err := url.Parse(payload.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	state := parsed.Query().Get("state")
	if state == "" || parsed.Query().Get("scope") != config.GoogleDriveScope || parsed.Query().Get("access_type") != "offline" {
		t.Fatal("authorization URL did not contain the required OAuth parameters")
	}
	callback := doJSON(t, client, http.MethodGet, "/api/v1/drive/accounts/connect/callback?state="+url.QueryEscape(state)+"&error=access_denied", "", nil)
	if callback.StatusCode != http.StatusFound || callback.Header.Get("Location") != "/?oauth=cancelled" {
		t.Fatalf("callback cancellation: %d %s", callback.StatusCode, callback.Header.Get("Location"))
	}
	callback.Body.Close()
	reuse := doJSON(t, client, http.MethodGet, "/api/v1/drive/accounts/connect/callback?state="+url.QueryEscape(state)+"&error=access_denied", "", nil)
	if reuse.StatusCode != http.StatusBadRequest {
		t.Fatalf("reused state status: %d", reuse.StatusCode)
	}
	reuse.Body.Close()
}

func TestDriveAccountListReconnectAndDisconnect(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://drive.example.com/api/v1/drive/accounts/connect/callback"}
	accountID := "11111111-1111-4111-8111-111111111111"
	err := dbqueries.New(server.db).UpsertDriveAccount(context.Background(), dbqueries.UpsertDriveAccountParams{
		ID: accountID, GoogleAccountID: "google-account", Email: "owner@example.com", RefreshTokenCiphertext: []byte("ciphertext"), RefreshTokenNonce: []byte("123456789012"),
		StorageUsedBytes: sql.NullInt64{Int64: 42, Valid: true}, StorageLimitBytes: sql.NullInt64{Int64: 100, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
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

	list := doJSON(t, client, http.MethodGet, "/api/v1/drive/accounts", "", nil)
	if list.StatusCode != http.StatusOK {
		t.Fatalf("list status: %d", list.StatusCode)
	}
	var payload struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.NewDecoder(list.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	list.Body.Close()
	if len(payload.Accounts) != 1 || payload.Accounts[0]["id"] != accountID || payload.Accounts[0]["email"] != "owner@example.com" {
		t.Fatalf("unexpected account list: %#v", payload)
	}
	if _, ok := payload.Accounts[0]["refreshTokenCiphertext"]; ok {
		t.Fatal("account list exposed refresh token data")
	}

	reconnect := doJSON(t, client, http.MethodPost, "/api/v1/drive/accounts/"+accountID+"/reconnect", "", map[string]string{"X-CSRF-Token": csrf.Token})
	if reconnect.StatusCode != http.StatusOK {
		t.Fatalf("reconnect status: %d", reconnect.StatusCode)
	}
	reconnect.Body.Close()

	disconnect := doJSON(t, client, http.MethodDelete, "/api/v1/drive/accounts/"+accountID, "", map[string]string{"X-CSRF-Token": csrf.Token})
	if disconnect.StatusCode != http.StatusNoContent {
		t.Fatalf("disconnect status: %d", disconnect.StatusCode)
	}
	disconnect.Body.Close()
	missing := doJSON(t, client, http.MethodDelete, "/api/v1/drive/accounts/"+accountID, "", map[string]string{"X-CSRF-Token": csrf.Token})
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing disconnect status: %d", missing.StatusCode)
	}
	missing.Body.Close()
}

func TestDriveFileListingUsesOpaquePaginationAndFolderScope(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://drive.example.com/api/v1/drive/accounts/connect/callback"}
	server.config.TokenEncryptionKey = [32]byte{7, 8, 9}
	accountID := "11111111-1111-4111-8111-111111111111"
	queries := dbqueries.New(server.db)
	ciphertext, nonce, err := encryptDriveRefreshToken(server.config.TokenEncryptionKey, "google-account", "saved-refresh-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.UpsertDriveAccount(context.Background(), dbqueries.UpsertDriveAccountParams{
		ID: accountID, GoogleAccountID: "google-account", Email: "owner@example.com",
		RefreshTokenCiphertext: ciphertext, RefreshTokenNonce: nonce,
	}); err != nil {
		t.Fatal(err)
	}
	refreshFailure, rateLimited := false, false
	client := newClient(t, server.Handler())
	login := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	login.Body.Close()
	upstream := googleTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "oauth2.googleapis.com" && request.URL.Path == "/token" {
			if refreshFailure {
				return googleTestResponse(http.StatusBadRequest, `{"error":"invalid_grant","error_description":"refresh-token-secret"}`), nil
			}
			return googleTestResponse(http.StatusOK, `{"access_token":"live-list-test","token_type":"Bearer","expires_in":3600}`), nil
		}
		if request.URL.Host != "www.googleapis.com" || request.URL.Path != "/drive/v3/files" || request.Header.Get("Authorization") != "Bearer live-list-test" {
			t.Errorf("unexpected Drive API request: %s %s", request.Method, request.URL.String())
			return googleTestResponse(http.StatusNotFound, `{}`), nil
		}
		if request.URL.Query().Get("orderBy") != "modifiedTime desc" {
			t.Errorf("default file order = %q, want modifiedTime desc", request.URL.Query().Get("orderBy"))
		}
		if request.URL.Query().Get("pageToken") != "" {
			return googleTestResponse(http.StatusOK, `{"files":[{"id":"root-c","name":"Gamma","mimeType":"text/plain","modifiedTime":"2026-01-01T00:00:00Z"}]}`), nil
		}
		if strings.Contains(request.URL.Query().Get("q"), "mimeType = 'application/vnd.google-apps.folder'") {
			return googleTestResponse(http.StatusOK, `{"files":[{"id":"folder-root","name":"Projects","mimeType":"application/vnd.google-apps.folder","parents":["root"],"modifiedTime":"2026-01-01T00:00:00Z"}]}`), nil
		}
		if rateLimited {
			return googleTestResponse(http.StatusTooManyRequests, `{"error":{"message":"private provider response"}}`), nil
		}
		if strings.Contains(request.URL.Query().Get("q"), "folder-id") {
			return googleTestResponse(http.StatusOK, `{"files":[{"id":"nested","name":"Nested","mimeType":"text/plain","parents":["folder-id"],"modifiedTime":"2026-01-01T00:00:00Z"}]}`), nil
		}
		return googleTestResponse(http.StatusOK, `{"nextPageToken":"saved-google-page-token","files":[{"id":"root-a","name":"Alpha","mimeType":"text/plain","modifiedTime":"2026-01-01T00:00:00Z"},{"id":"root-b","name":"Beta","mimeType":"text/plain","modifiedTime":"2026-01-01T00:00:00Z"}]}`), nil
	})
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: upstream})
	listPage := func(path string) (int, []map[string]any, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://drivedeck.test"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var result struct {
			Files      []map[string]any `json:"files"`
			NextCursor *string          `json:"nextCursor"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		cursor := ""
		if result.NextCursor != nil {
			cursor = *result.NextCursor
		}
		return response.StatusCode, result.Files, cursor
	}
	status, first, cursor := listPage("/api/v1/drive/accounts/" + accountID + "/files?pageSize=2")
	if status != http.StatusOK || len(first) != 2 || cursor == "" {
		t.Fatalf("unexpected first page: status=%d files=%d cursor=%q", status, len(first), cursor)
	}
	decodedCursor, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || cursor == "2" || len(decodedCursor) == 0 || strings.Contains(string(decodedCursor), "saved-google-page-token") {
		t.Fatal("file cursor is not encoded as an opaque API token")
	}
	status, second, next := listPage("/api/v1/drive/accounts/" + accountID + "/files?pageSize=2&cursor=" + url.QueryEscape(cursor))
	if status != http.StatusOK || len(second) != 1 || next != "" || first[0]["id"] == second[0]["id"] {
		t.Fatalf("unexpected second page: status=%d files=%#v cursor=%q", status, second, next)
	}
	status, nested, _ := listPage("/api/v1/drive/accounts/" + accountID + "/files?parentId=folder-id")
	if status != http.StatusOK || len(nested) != 1 || nested[0]["id"] != "nested" {
		t.Fatalf("unexpected folder listing: status=%d files=%#v", status, nested)
	}
	status, foldersOnly, _ := listPage("/api/v1/drive/accounts/" + accountID + "/files?foldersOnly=true")
	if status != http.StatusOK || len(foldersOnly) != 1 || foldersOnly[0]["isFolder"] != true {
		t.Fatalf("unexpected folders-only listing: status=%d files=%#v", status, foldersOnly)
	}
	status, _, _ = listPage("/api/v1/drive/accounts/" + accountID + "/files?cursor=invalid")
	if status != http.StatusBadRequest {
		t.Fatalf("invalid cursor status: %d", status)
	}
	status, _, _ = listPage("/api/v1/drive/accounts/missing/files")
	if status != http.StatusNotFound {
		t.Fatalf("missing account status: %d", status)
	}
	rateLimited = true
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://drivedeck.test/api/v1/drive/accounts/"+accountID+"/files", nil)
	if err != nil {
		t.Fatal(err)
	}
	limited, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var limitedBody map[string]string
	if err := json.NewDecoder(limited.Body).Decode(&limitedBody); err != nil {
		t.Fatal(err)
	}
	limited.Body.Close()
	if limited.StatusCode != http.StatusServiceUnavailable || limitedBody["code"] != "drive_rate_limited" || strings.Contains(limitedBody["message"], "private provider response") {
		t.Fatalf("unexpected safe rate-limit result: status=%d body=%v", limited.StatusCode, limitedBody)
	}
	account, err := queries.GetDriveAccount(context.Background(), accountID)
	if err != nil || account.Status != "connected" {
		t.Fatal("rate limiting incorrectly changed account status")
	}
	refreshFailure = true
	request, err = http.NewRequestWithContext(ctx, http.MethodGet, "http://drivedeck.test/api/v1/drive/accounts/"+accountID+"/files", nil)
	if err != nil {
		t.Fatal(err)
	}
	failedRefresh, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var refreshBody map[string]string
	if err := json.NewDecoder(failedRefresh.Body).Decode(&refreshBody); err != nil {
		t.Fatal(err)
	}
	failedRefresh.Body.Close()
	if failedRefresh.StatusCode != http.StatusBadGateway || refreshBody["code"] != "drive_reconnect_required" || strings.Contains(refreshBody["message"], "refresh-token-secret") {
		t.Fatalf("unexpected safe refresh failure: status=%d body=%v", failedRefresh.StatusCode, refreshBody)
	}
	account, err = queries.GetDriveAccount(context.Background(), accountID)
	if err != nil || account.Status != "reconnect_required" || account.StatusMessage.String != "Google authorization expired. Reconnect this account." {
		t.Fatal("refresh failure did not mark the account as reconnect-required")
	}
}

func TestDriveFileListingMarksUndecryptableCredentialForReconnect(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://drive.example.com/api/v1/drive/accounts/connect/callback"}
	server.config.TokenEncryptionKey = [32]byte{8, 7, 6}
	accountID := "11111111-1111-4111-8111-111111111111"
	if err := dbqueries.New(server.db).UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{
		ID: accountID, GoogleAccountID: "google-account", Email: "owner@example.test",
		RefreshTokenCiphertext: []byte("ciphertext-from-another-key"), RefreshTokenNonce: []byte("123456789012"),
	}); err != nil {
		t.Fatal(err)
	}
	client := newClient(t, server.Handler())
	login := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	login.Body.Close()
	response := doJSON(t, client, http.MethodGet, "/api/v1/drive/accounts/"+accountID+"/files", "", nil)
	var body map[string]string
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadGateway || body["code"] != "drive_reconnect_required" {
		t.Fatalf("unexpected response: HTTP %d body=%v", response.StatusCode, body)
	}
	account, err := dbqueries.New(server.db).GetDriveAccount(t.Context(), accountID)
	if err != nil || account.Status != "reconnect_required" {
		t.Fatal("undecryptable credential was not marked for reconnection")
	}
}

func TestMergedDriveFilesSearchesAndPaginatesEveryAccount(t *testing.T) {
	server := testServer(t)
	defer server.Close()
	server.config.GoogleOAuth = &config.GoogleOAuth{ClientID: "client-id", ClientSecret: "client-secret", RedirectURI: "https://drive.example.com/api/v1/drive/accounts/connect/callback"}
	server.config.TokenEncryptionKey = [32]byte{9, 8, 7, 6}
	queries := dbqueries.New(server.db)
	for _, account := range []struct{ id, googleID, email, refresh string }{
		{"11111111-1111-4111-8111-111111111111", "google-a", "a@example.test", "refresh-a"},
		{"22222222-2222-4222-8222-222222222222", "google-b", "b@example.test", "refresh-b"},
	} {
		ciphertext, nonce, err := encryptDriveRefreshToken(server.config.TokenEncryptionKey, account.googleID, account.refresh)
		if err != nil {
			t.Fatal(err)
		}
		if err := queries.UpsertDriveAccount(t.Context(), dbqueries.UpsertDriveAccountParams{
			ID: account.id, GoogleAccountID: account.googleID, Email: account.email,
			RefreshTokenCiphertext: ciphertext, RefreshTokenNonce: nonce,
		}); err != nil {
			t.Fatal(err)
		}
	}
	client := newClient(t, server.Handler())
	login := doJSON(t, client, http.MethodPost, "/api/v1/auth/login", `{"password":"initial secure password"}`, nil)
	login.Body.Close()
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: googleTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == "oauth2.googleapis.com" && request.URL.Path == "/token" {
			if err := request.ParseForm(); err != nil {
				t.Fatal(err)
			}
			switch request.Form.Get("refresh_token") {
			case "refresh-a":
				return googleTestResponse(http.StatusOK, `{"access_token":"access-a","token_type":"Bearer","expires_in":3600}`), nil
			case "refresh-b":
				return googleTestResponse(http.StatusOK, `{"access_token":"access-b","token_type":"Bearer","expires_in":3600}`), nil
			default:
				t.Error("unknown refresh token")
			}
		}
		if request.URL.Host != "www.googleapis.com" || request.URL.Path != "/drive/v3/files" {
			t.Errorf("unexpected URL host/path %s%s", request.URL.Host, request.URL.Path)
		}
		account := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer access-")
		if account != "a" && account != "b" {
			t.Errorf("unexpected account token")
		}
		query := request.URL.Query().Get("q")
		if strings.Contains(query, "name contains 'Annual Budget'") {
			return googleTestResponse(http.StatusOK, fmt.Sprintf(`{"files":[{"id":"match-%s","name":"Annual Budget %s.pdf","mimeType":"application/pdf","modifiedTime":"2026-12-01T00:00:00Z"}]}`, account, strings.ToUpper(account))), nil
		}
		if !strings.Contains(query, "'root' in parents") {
			t.Errorf("merged listing was not scoped to root: q=%q", query)
		}
		if request.URL.Query().Get("pageToken") == "" {
			return googleTestResponse(http.StatusOK, fmt.Sprintf(`{"nextPageToken":"next-%s","files":[{"id":"first-%s","name":"File %s A","mimeType":"text/plain","modifiedTime":"2026-12-01T00:00:00Z"}]}`, account, account, strings.ToUpper(account))), nil
		}
		if request.URL.Query().Get("pageToken") != "next-"+account {
			t.Error("cursor used another account's Drive page token")
		}
		return googleTestResponse(http.StatusOK, fmt.Sprintf(`{"files":[{"id":"second-%s","name":"File %s B","mimeType":"text/plain","modifiedTime":"2026-12-02T00:00:00Z"}]}`, account, strings.ToUpper(account))), nil
	})})
	list := func(path string) (int, []map[string]any, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://drivedeck.test"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body struct {
			Files  []map[string]any `json:"files"`
			Cursor string           `json:"nextCursor"`
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body.Files, body.Cursor
	}
	status, first, cursor := list("/api/v1/drive/files?pageSize=1")
	if status != http.StatusOK || len(first) != 2 || cursor == "" {
		t.Fatalf("merged first page: status=%d files=%d cursor=%t", status, len(first), cursor != "")
	}
	if first[0]["accountEmail"] == first[1]["accountEmail"] {
		t.Fatal("merged results were not labelled by separate accounts")
	}
	status, second, next := list("/api/v1/drive/files?pageSize=1&cursor=" + url.QueryEscape(cursor))
	if status != http.StatusOK || len(second) != 2 || next != "" {
		t.Fatalf("merged continuation: status=%d files=%d next=%t", status, len(second), next != "")
	}
	if first[0]["id"] == second[0]["id"] || first[1]["id"] == second[1]["id"] {
		t.Fatal("merged continuation repeated the first page")
	}
	status, _, _ = list("/api/v1/drive/files?pageSize=1&query=different&cursor=" + url.QueryEscape(cursor))
	if status != http.StatusBadRequest {
		t.Fatalf("cursor was accepted for a different search: %d", status)
	}
	status, matches, _ := list("/api/v1/drive/files?query=Annual%20Budget")
	if status != http.StatusOK || len(matches) != 2 || matches[0]["id"] == matches[1]["id"] {
		t.Fatalf("cross-account search missed results: status=%d files=%d", status, len(matches))
	}
}

func newClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, Transport: roundTripTransport{handler: handler}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}

type roundTripTransport struct{ handler http.Handler }

func (transport roundTripTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	request.URL.Scheme = "http"
	request.URL.Host = "drivedeck.test"
	transport.handler.ServeHTTP(recorder, request)
	return recorder.Result(), nil
}

func doJSON(t *testing.T, client *http.Client, method, path, body string, headers map[string]string) *http.Response {
	t.Helper()
	requestURL, err := url.Parse("http://drivedeck.test" + path)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, requestURL.String(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

var _ = base64.RawURLEncoding
