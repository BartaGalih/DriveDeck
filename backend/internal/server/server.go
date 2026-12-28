package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"drivedeck/backend/internal/auth"
	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database"
	"drivedeck/backend/internal/database/dbqueries"
	"drivedeck/backend/web"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
	"google.golang.org/api/drive/v3"
)

type Server struct {
	db            *sql.DB
	config        config.Config
	store         *auth.Store
	workerCtx     context.Context
	stopWorkers   context.CancelFunc
	workerGroup   sync.WaitGroup
	transferWake  chan struct{}
	loginMu       sync.Mutex
	loginAttempts map[string]loginAttempt
	loginPrunedAt time.Time
}

type loginAttempt struct {
	started time.Time
	count   int
}

const (
	loginWindow = 15 * time.Minute
	loginLimit  = 5
)

func New(ctx context.Context, settings config.Config) (*Server, error) {
	db, err := database.Open(ctx, settings.DatabasePath)
	if err != nil {
		return nil, err
	}
	store := auth.NewStore(db)
	if err := store.Bootstrap(ctx); err != nil {
		db.Close()
		return nil, err
	}
	workerCtx, stopWorkers := context.WithCancel(context.Background())
	server := &Server{db: db, config: settings, store: store, workerCtx: workerCtx, stopWorkers: stopWorkers, transferWake: make(chan struct{}, 1), loginAttempts: make(map[string]loginAttempt)}
	if err := dbqueries.New(db).RecoverInterruptedTransferJobs(ctx); err != nil {
		stopWorkers()
		db.Close()
		return nil, err
	}
	server.startTransferWorkers(2)
	return server, nil
}

func (server *Server) Close() error {
	server.stopWorkers()
	server.workerGroup.Wait()
	return server.db.Close()
}

func (server *Server) Handler() http.Handler {
	router := chi.NewRouter()
	originProtection := http.NewCrossOriginProtection()
	originProtection.SetDenyHandler(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "Cross-origin request denied.")
	}))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("X-Content-Type-Options", "nosniff")
			writer.Header().Set("Referrer-Policy", "no-referrer")
			writer.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
			if request.URL.Path == "/api" || strings.HasPrefix(request.URL.Path, "/api/") {
				writer.Header().Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(writer, request)
		})
	})
	router.Use(originProtection.Handler)
	router.Get("/api/v1/health", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
	})
	router.Get("/api/v1/auth/session", server.session)
	router.Post("/api/v1/auth/login", server.login)
	router.Post("/api/v1/auth/logout", server.requireSession(server.logout))
	router.Get("/api/v1/auth/csrf", server.requireSession(server.csrf))
	router.Post("/api/v1/auth/password", server.requireSession(server.changePassword))
	router.Post("/api/v1/drive/accounts/connect", server.requireSession(server.startDriveConnection))
	router.Get("/api/v1/drive/accounts/connect/callback", server.requireSession(server.completeDriveConnection))
	router.Get("/api/v1/drive/accounts", server.requireSession(server.listDriveAccounts))
	router.Get("/api/v1/drive/files", server.requireSession(server.listMergedDriveFiles))
	router.Delete("/api/v1/drive/accounts/{accountId}", server.requireSession(server.disconnectDriveAccount))
	router.Post("/api/v1/drive/accounts/{accountId}/reconnect", server.requireSession(server.reconnectDriveAccount))
	router.Get("/api/v1/drive/accounts/{accountId}/files", server.requireSession(server.listDriveFiles))
	router.Post("/api/v1/drive/accounts/{accountId}/files", server.requireSession(server.uploadDriveFile))
	router.Post("/api/v1/drive/accounts/{accountId}/folders", server.requireSession(server.createDriveFolder))
	router.Patch("/api/v1/drive/accounts/{accountId}/files/{fileId}", server.requireSession(server.updateDriveFile))
	router.Get("/api/v1/drive/accounts/{accountId}/files/{fileId}/content", server.requireSession(server.streamDriveFile))
	router.Post("/api/v1/drive/accounts/{accountId}/files/{fileId}/trash", server.requireSession(server.trashDriveFile))
	router.Post("/api/v1/drive/accounts/{accountId}/files/{fileId}/restore", server.requireSession(server.restoreDriveFile))
	router.Post("/api/v1/drive/accounts/{accountId}/files/{fileId}/move", server.requireSession(server.moveDriveFile))
	router.Get("/api/v1/drive/transfers", server.requireSession(server.listTransferJobs))
	router.Post("/api/v1/drive/transfers", server.requireSession(server.createTransferJob))
	router.Post("/api/v1/drive/transfers/{jobId}/retry", server.requireSession(server.retryTransferJob))
	router.Delete("/api/v1/drive/transfers/{jobId}", server.requireSession(server.deleteTransferJob))
	router.NotFound(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/api" || strings.HasPrefix(request.URL.Path, "/api/") {
			writeError(writer, http.StatusNotFound, "not_found", "Resource not found.")
			return
		}
		server.frontend(writer, request)
	})
	return router
}

type requestContextKey string

const sessionKey requestContextKey = "session"

func (server *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		session, err := server.store.Session(request.Context(), sessionCookie(request))
		if errors.Is(err, auth.ErrUnauthorized) {
			writeError(writer, http.StatusUnauthorized, "unauthorized", "Authentication required.")
			return
		}
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read the session.")
			return
		}
		next(writer, request.WithContext(context.WithValue(request.Context(), sessionKey, session)))
	}
}

func (server *Server) login(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	if input.Password == "" || len(input.Password) > auth.MaxPasswordBytes {
		writeError(writer, http.StatusBadRequest, "invalid_password", "Enter a password of no more than 1024 UTF-8 bytes.")
		return
	}
	clientKey := request.RemoteAddr
	if host, _, err := net.SplitHostPort(clientKey); err == nil {
		clientKey = host
	}
	if !server.allowLogin(clientKey) {
		writeError(writer, http.StatusTooManyRequests, "rate_limited", "Too many login attempts. Try again later.")
		return
	}
	token, session, err := server.store.Login(request.Context(), input.Password, sessionCookie(request))
	if errors.Is(err, auth.ErrUnauthorized) {
		writeError(writer, http.StatusUnauthorized, "unauthorized", "Authentication required.")
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to sign in.")
		return
	}
	server.clearLoginAttempts(clientKey)
	setSessionCookie(writer, token, server.config.SecureCookies)
	writeSession(writer, session)
}

func (server *Server) allowLogin(key string) bool {
	now := time.Now()
	server.loginMu.Lock()
	defer server.loginMu.Unlock()
	if now.Sub(server.loginPrunedAt) >= loginWindow {
		for key, attempt := range server.loginAttempts {
			if now.Sub(attempt.started) >= loginWindow {
				delete(server.loginAttempts, key)
			}
		}
		server.loginPrunedAt = now
	}
	attempt := server.loginAttempts[key]
	if attempt.started.IsZero() && len(server.loginAttempts) >= 4096 {
		return false
	}
	if attempt.started.IsZero() || now.Sub(attempt.started) >= loginWindow {
		server.loginAttempts[key] = loginAttempt{started: now, count: 1}
		return true
	}
	if attempt.count >= loginLimit {
		return false
	}
	attempt.count++
	server.loginAttempts[key] = attempt
	return true
}

func (server *Server) clearLoginAttempts(key string) {
	server.loginMu.Lock()
	delete(server.loginAttempts, key)
	server.loginMu.Unlock()
}

func (server *Server) session(writer http.ResponseWriter, request *http.Request) {
	session, err := server.store.Session(request.Context(), sessionCookie(request))
	if errors.Is(err, auth.ErrUnauthorized) {
		writeJSON(writer, http.StatusOK, map[string]any{"authenticated": false})
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read the session.")
		return
	}
	writeSession(writer, session)
}

func writeSession(writer http.ResponseWriter, session auth.Session) {
	writeJSON(writer, http.StatusOK, map[string]any{"authenticated": true, "user": map[string]string{"role": "owner"}, "expiresAt": session.ExpiresAt})
}

func (server *Server) logout(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	if err := server.store.Logout(request.Context(), request.Context().Value(sessionKey).(auth.Session)); err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to sign out.")
		return
	}
	clearSessionCookie(writer, server.config.SecureCookies)
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) csrf(writer http.ResponseWriter, request *http.Request) {
	session := request.Context().Value(sessionKey).(auth.Session)
	writeJSON(writer, http.StatusOK, map[string]string{"token": session.CSRFToken()})
}

func (server *Server) changePassword(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	var input struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if !decodeJSON(writer, request, &input) {
		return
	}
	if input.CurrentPassword == "" || len(input.CurrentPassword) > auth.MaxPasswordBytes {
		writeError(writer, http.StatusBadRequest, "invalid_password", "Enter your current password.")
		return
	}
	if err := auth.ValidateNewPassword(input.NewPassword); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_password", err.Error())
		return
	}
	err := server.store.ChangePassword(request.Context(), request.Context().Value(sessionKey).(auth.Session), input.CurrentPassword, input.NewPassword)
	if errors.Is(err, auth.ErrUnauthorized) {
		writeError(writer, http.StatusUnauthorized, "unauthorized", "Authentication required.")
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to change the password.")
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) startDriveConnection(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	if server.config.GoogleOAuth == nil {
		writeError(writer, http.StatusServiceUnavailable, "oauth_not_configured", "Google OAuth is not configured.")
		return
	}
	session := request.Context().Value(sessionKey).(auth.Session)
	state, expiresAt, err := server.store.CreateOAuthState(request.Context(), session)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to start Google authorization.")
		return
	}
	url := server.config.GoogleOAuth.OAuth2Config().AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"))
	writeJSON(writer, http.StatusOK, map[string]any{"authorizationUrl": url, "expiresAt": expiresAt})
}

func (server *Server) completeDriveConnection(writer http.ResponseWriter, request *http.Request) {
	if server.config.GoogleOAuth == nil {
		writeError(writer, http.StatusServiceUnavailable, "oauth_not_configured", "Google OAuth is not configured.")
		return
	}
	state := request.URL.Query().Get("state")
	if err := server.store.ConsumeOAuthState(request.Context(), request.Context().Value(sessionKey).(auth.Session), state); err != nil {
		if errors.Is(err, auth.ErrInvalidOAuthState) {
			writeError(writer, http.StatusBadRequest, "invalid_oauth_state", "The Google authorization request is invalid or expired.")
			return
		}
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to verify Google authorization.")
		return
	}
	if request.URL.Query().Get("error") != "" {
		http.Redirect(writer, request, "/?oauth=cancelled", http.StatusFound)
		return
	}
	code := request.URL.Query().Get("code")
	if code == "" {
		writeError(writer, http.StatusBadRequest, "missing_oauth_code", "Google did not return an authorization code.")
		return
	}
	switch err := server.connectDriveAccount(request.Context(), code); {
	case errors.Is(err, errDriveAuthorization):
		writeError(writer, http.StatusBadGateway, "oauth_exchange_failed", "Google did not complete authorization. Start a new connection and grant access.")
		return
	case errors.Is(err, errDriveProfile):
		writeError(writer, http.StatusBadGateway, "drive_profile_failed", "Unable to read Google Drive account details. Try connecting again.")
		return
	case err != nil:
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to save the Google Drive account.")
		return
	}
	http.Redirect(writer, request, "/?oauth=authorized", http.StatusFound)
}

func (server *Server) listDriveAccounts(writer http.ResponseWriter, request *http.Request) {
	accounts, err := dbqueries.New(server.db).ListDriveAccounts(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to list Google Drive accounts.")
		return
	}
	response := make([]map[string]any, 0, len(accounts))
	for _, account := range accounts {
		response = append(response, map[string]any{
			"id": account.ID, "email": account.Email, "status": account.Status,
			"statusMessage":     nullableString(account.StatusMessage),
			"storageUsedBytes":  nullableInt64(account.StorageUsedBytes),
			"storageLimitBytes": nullableInt64(account.StorageLimitBytes),
			"createdAt":         account.CreatedAt, "updatedAt": account.UpdatedAt,
		})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"accounts": response})
}

func (server *Server) disconnectDriveAccount(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	removed, err := dbqueries.New(server.db).DeleteDriveAccount(request.Context(), chi.URLParam(request, "accountId"))
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to disconnect the Google Drive account.")
		return
	}
	if removed == 0 {
		writeError(writer, http.StatusNotFound, "not_found", "Google Drive account not found.")
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) reconnectDriveAccount(writer http.ResponseWriter, request *http.Request) {
	if !server.validCSRF(request) {
		writeError(writer, http.StatusForbidden, "csrf_failed", "CSRF token is invalid.")
		return
	}
	if server.config.GoogleOAuth == nil {
		writeError(writer, http.StatusServiceUnavailable, "oauth_not_configured", "Google OAuth is not configured.")
		return
	}
	if _, err := dbqueries.New(server.db).GetDriveAccount(request.Context(), chi.URLParam(request, "accountId")); errors.Is(err, sql.ErrNoRows) {
		writeError(writer, http.StatusNotFound, "not_found", "Google Drive account not found.")
		return
	} else if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read the Google Drive account.")
		return
	}
	session := request.Context().Value(sessionKey).(auth.Session)
	state, expiresAt, err := server.store.CreateOAuthState(request.Context(), session)
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to start Google authorization.")
		return
	}
	authorizationURL := server.config.GoogleOAuth.OAuth2Config().AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"))
	writeJSON(writer, http.StatusOK, map[string]any{"authorizationUrl": authorizationURL, "expiresAt": expiresAt})
}

func (server *Server) listDriveFiles(writer http.ResponseWriter, request *http.Request) {
	accountID := chi.URLParam(request, "accountId")
	account, err := dbqueries.New(server.db).GetDriveAccount(request.Context(), accountID)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(writer, http.StatusNotFound, "not_found", "Google Drive account not found.")
		return
	} else if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read the Google Drive account.")
		return
	}
	query := request.URL.Query()
	pageSize := int64(100)
	if raw := query.Get("pageSize"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 || parsed > 1000 {
			writeError(writer, http.StatusBadRequest, "invalid_page_size", "pageSize must be between 1 and 1000.")
			return
		}
		pageSize = parsed
	}
	parentID := query.Get("parentId")
	orderBy, direction := query.Get("orderBy"), query.Get("orderDirection")
	if orderBy == "" {
		orderBy = "modifiedTime"
	}
	if direction == "" {
		direction = "desc"
	}
	if (orderBy != "name" && orderBy != "modifiedTime") || (direction != "asc" && direction != "desc") {
		writeError(writer, http.StatusBadRequest, "invalid_order", "orderBy or orderDirection is invalid.")
		return
	}
	trashed := query.Get("trashed") == "true"
	foldersOnly := query.Get("foldersOnly") == "true"
	if raw := query.Get("foldersOnly"); raw != "" && raw != "true" && raw != "false" {
		writeError(writer, http.StatusBadRequest, "invalid_folder_filter", "foldersOnly must be true or false.")
		return
	}
	if raw := query.Get("trashed"); raw != "" && raw != "true" && raw != "false" {
		writeError(writer, http.StatusBadRequest, "invalid_trash_filter", "trashed must be true or false.")
		return
	}
	pageToken := ""
	if cursor := query.Get("cursor"); cursor != "" {
		decoded, err := decryptOpaqueCursor(server.config.TokenEncryptionKey, accountID, cursor)
		var continuation struct {
			AccountID   string `json:"a"`
			ParentID    string `json:"p"`
			PageSize    int64  `json:"s"`
			OrderBy     string `json:"o"`
			Direction   string `json:"d"`
			Trashed     bool   `json:"x"`
			FoldersOnly bool   `json:"f"`
			PageToken   string `json:"t"`
		}
		if err != nil || json.Unmarshal(decoded, &continuation) != nil || continuation.AccountID != accountID || continuation.ParentID != parentID || continuation.PageSize != pageSize || continuation.OrderBy != orderBy || continuation.Direction != direction || continuation.Trashed != trashed || continuation.FoldersOnly != foldersOnly || continuation.PageToken == "" {
			writeError(writer, http.StatusBadRequest, "invalid_cursor", "The file cursor is invalid.")
			return
		}
		pageToken = continuation.PageToken
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	service, err := server.driveService(ctx, account)
	if err != nil {
		if errors.Is(err, errDriveUnavailable) && server.config.GoogleOAuth == nil {
			writeError(writer, http.StatusServiceUnavailable, "oauth_not_configured", "Google OAuth is not configured.")
			return
		}
		if errors.Is(err, errDriveCredential) {
			_ = dbqueries.New(server.db).SetDriveAccountStatus(context.WithoutCancel(ctx), dbqueries.SetDriveAccountStatusParams{
				Status: "reconnect_required", StatusMessage: sql.NullString{String: "Saved credential cannot be decrypted. Reconnect this account.", Valid: true}, ID: account.ID,
			})
			writeError(writer, http.StatusBadGateway, "drive_reconnect_required", "The saved Google Drive credential is unavailable. Reconnect this account.")
			return
		}
		writeError(writer, http.StatusInternalServerError, "credential_unavailable", "Unable to read the saved Google Drive credential.")
		return
	}
	driveQuery := "trashed = " + strconv.FormatBool(trashed)
	if trashed {
		parentID = ""
	} else if parentID == "" {
		driveQuery += " and 'root' in parents"
	} else {
		driveQuery += " and '" + strings.ReplaceAll(parentID, "'", "\\'") + "' in parents"
	}
	if foldersOnly {
		driveQuery += " and mimeType = 'application/vnd.google-apps.folder'"
	}
	orderField := "name"
	if orderBy == "modifiedTime" {
		orderField = "modifiedTime"
	}
	if direction == "desc" {
		orderField += " desc"
	} else {
		orderField += " asc"
	}
	page, err := service.Files.List().Q(driveQuery).PageSize(pageSize).PageToken(pageToken).OrderBy(orderField).Fields("nextPageToken,files(id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed)").Context(ctx).Do()
	if err != nil {
		switch classifyDriveAPIError(err) {
		case errDriveReconnect:
			_ = dbqueries.New(server.db).SetDriveAccountStatus(context.WithoutCancel(ctx), dbqueries.SetDriveAccountStatusParams{
				Status: "reconnect_required", StatusMessage: sql.NullString{String: "Google authorization expired. Reconnect this account.", Valid: true}, ID: account.ID,
			})
			writeError(writer, http.StatusBadGateway, "drive_reconnect_required", "Google authorization expired. Reconnect this account.")
		case errDriveRateLimited:
			writeError(writer, http.StatusServiceUnavailable, "drive_rate_limited", "Google Drive is temporarily rate limiting requests. Try again shortly.")
		default:
			writeError(writer, http.StatusBadGateway, "drive_unavailable", "Unable to list files from Google Drive. Try again.")
		}
		return
	}
	var nextCursor any
	if page.NextPageToken != "" {
		encoded, err := json.Marshal(struct {
			AccountID   string `json:"a"`
			ParentID    string `json:"p"`
			PageSize    int64  `json:"s"`
			OrderBy     string `json:"o"`
			Direction   string `json:"d"`
			Trashed     bool   `json:"x"`
			FoldersOnly bool   `json:"f"`
			PageToken   string `json:"t"`
		}{accountID, parentID, pageSize, orderBy, direction, trashed, foldersOnly, page.NextPageToken})
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to create the file cursor.")
			return
		}
		nextCursor, err = encryptOpaqueCursor(server.config.TokenEncryptionKey, accountID, encoded)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to create the file cursor.")
			return
		}
	}
	items := make([]map[string]any, 0, len(page.Files))
	for _, file := range page.Files {
		parent := sql.NullString{}
		if len(file.Parents) > 0 {
			parent = sql.NullString{String: file.Parents[0], Valid: true}
		}
		size := sql.NullInt64{}
		if file.Size >= 0 && !strings.HasPrefix(file.MimeType, "application/vnd.google-apps.") {
			size = sql.NullInt64{Int64: file.Size, Valid: true}
		}
		checksum := sql.NullString{}
		if file.Md5Checksum != "" {
			checksum = sql.NullString{String: file.Md5Checksum, Valid: true}
		}
		webURL := sql.NullString{}
		if file.WebViewLink != "" {
			webURL = sql.NullString{String: file.WebViewLink, Valid: true}
		}
		modified := file.ModifiedTime
		if modified == "" {
			modified = time.Now().UTC().Format(time.RFC3339)
		}
		if err := dbqueries.New(server.db).UpsertDriveFile(ctx, dbqueries.UpsertDriveFileParams{
			AccountID: accountID, DriveFileID: file.Id, ParentID: parent, Name: file.Name, MimeType: file.MimeType,
			IsFolder: boolToInt64(file.MimeType == "application/vnd.google-apps.folder"), SizeBytes: size,
			ModifiedTime: modified, Md5Checksum: checksum, Trashed: boolToInt64(file.Trashed), WebViewUrl: webURL,
		}); err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to cache Drive file metadata.")
			return
		}
		items = append(items, map[string]any{
			"id": file.Id, "accountId": accountID, "accountEmail": account.Email, "parentId": nullableString(parent), "name": file.Name,
			"mimeType": file.MimeType, "isFolder": file.MimeType == "application/vnd.google-apps.folder",
			"sizeBytes": nullableInt64(size), "modifiedTime": modified, "md5Checksum": nullableString(checksum),
			"trashed": file.Trashed, "webViewUrl": nullableString(webURL),
		})
	}
	writeJSON(writer, http.StatusOK, map[string]any{"files": items, "nextCursor": nextCursor, "fetchedAt": time.Now().UTC().Format(time.RFC3339)})
}

type mergedDriveCursor struct {
	AccountIDs  []string          `json:"a"`
	Query       string            `json:"q"`
	PageSize    int64             `json:"s"`
	OrderBy     string            `json:"o"`
	Direction   string            `json:"d"`
	Trashed     bool              `json:"x"`
	FoldersOnly bool              `json:"f"`
	PageTokens  map[string]string `json:"t"`
}

type mergedDrivePage struct {
	account dbqueries.DriveAccount
	files   []*drive.File
	next    string
	err     error
}

type mergedDriveWarning struct {
	AccountID    string `json:"accountId"`
	AccountEmail string `json:"accountEmail"`
	Code         string `json:"code"`
	Message      string `json:"message"`
}

func (server *Server) listMergedDriveFiles(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	search := strings.TrimSpace(query.Get("query"))
	if len(search) > 500 {
		writeError(writer, http.StatusBadRequest, "invalid_query", "Search query must be 500 characters or fewer.")
		return
	}
	pageSize := int64(100)
	if raw := query.Get("pageSize"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 || parsed > 1000 {
			writeError(writer, http.StatusBadRequest, "invalid_page_size", "pageSize must be between 1 and 1000.")
			return
		}
		pageSize = parsed
	}
	orderBy, direction := query.Get("orderBy"), query.Get("orderDirection")
	if orderBy == "" {
		orderBy = "modifiedTime"
	}
	if direction == "" {
		direction = "desc"
	}
	if (orderBy != "name" && orderBy != "modifiedTime") || (direction != "asc" && direction != "desc") {
		writeError(writer, http.StatusBadRequest, "invalid_order", "orderBy or orderDirection is invalid.")
		return
	}
	trashed := query.Get("trashed") == "true"
	foldersOnly := query.Get("foldersOnly") == "true"
	if raw := query.Get("foldersOnly"); raw != "" && raw != "true" && raw != "false" {
		writeError(writer, http.StatusBadRequest, "invalid_folder_filter", "foldersOnly must be true or false.")
		return
	}
	if raw := query.Get("trashed"); raw != "" && raw != "true" && raw != "false" {
		writeError(writer, http.StatusBadRequest, "invalid_trash_filter", "trashed must be true or false.")
		return
	}

	accounts, err := dbqueries.New(server.db).ListDriveAccounts(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to list Google Drive accounts.")
		return
	}
	connected := make([]dbqueries.DriveAccount, 0, len(accounts))
	accountIDs := make([]string, 0, len(accounts))
	for _, summary := range accounts {
		if summary.Status != "connected" {
			continue
		}
		account, err := dbqueries.New(server.db).GetDriveAccount(request.Context(), summary.ID)
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to read a Google Drive account.")
			return
		}
		connected = append(connected, account)
		accountIDs = append(accountIDs, account.ID)
	}

	pageTokens := make(map[string]string)
	if cursor := query.Get("cursor"); cursor != "" {
		decoded, err := decryptOpaqueCursor(server.config.TokenEncryptionKey, "merged-drive-files", cursor)
		var state mergedDriveCursor
		if err != nil || json.Unmarshal(decoded, &state) != nil || !sameStrings(state.AccountIDs, accountIDs) || state.Query != search || state.PageSize != pageSize || state.OrderBy != orderBy || state.Direction != direction || state.Trashed != trashed || state.FoldersOnly != foldersOnly || state.PageTokens == nil {
			writeError(writer, http.StatusBadRequest, "invalid_cursor", "The file cursor is invalid or does not match this search.")
			return
		}
		pageTokens = state.PageTokens
	}

	if len(connected) == 0 {
		writeJSON(writer, http.StatusOK, map[string]any{"files": []any{}, "nextCursor": nil, "fetchedAt": time.Now().UTC().Format(time.RFC3339)})
		return
	}
	if server.config.GoogleOAuth == nil {
		writeError(writer, http.StatusServiceUnavailable, "oauth_not_configured", "Google OAuth is not configured.")
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	results := make(chan mergedDrivePage, len(connected))
	for _, account := range connected {
		account := account
		if token, exists := pageTokens[account.ID]; exists && token == "" {
			continue
		}
		go func() {
			page, err := server.fetchDriveFilePage(ctx, account, "", search, orderBy, direction, pageSize, pageTokens[account.ID], trashed, foldersOnly)
			if err != nil {
				results <- mergedDrivePage{account: account, err: err}
				return
			}
			results <- mergedDrivePage{account: account, files: page.Files, next: page.NextPageToken}
		}()
	}
	items := make([]map[string]any, 0, len(connected)*int(pageSize))
	nextTokens := make(map[string]string, len(connected))
	warnings := make([]mergedDriveWarning, 0)
	for accountID, token := range pageTokens {
		nextTokens[accountID] = token
	}
	remaining := 0
	for _, account := range connected {
		if token, exists := pageTokens[account.ID]; !exists || token != "" {
			remaining++
		}
	}
	for index := 0; index < remaining; index++ {
		result := <-results
		if result.err != nil {
			warning, fatal := server.mergedDriveWarning(request.Context(), result.account, result.err)
			if fatal {
				writeError(writer, http.StatusServiceUnavailable, "drive_unavailable", "Unable to list files from connected Google Drive accounts. Try again.")
				return
			}
			warnings = append(warnings, warning)
			continue
		}
		nextTokens[result.account.ID] = result.next
		for _, file := range result.files {
			item, err := server.cacheAndSerializeDriveFile(ctx, result.account, file)
			if err != nil {
				writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to cache Drive file metadata.")
				return
			}
			items = append(items, item)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		left, right := strings.ToLower(items[i][orderBy].(string)), strings.ToLower(items[j][orderBy].(string))
		if left == right {
			leftAccount, rightAccount := items[i]["accountEmail"].(string), items[j]["accountEmail"].(string)
			if leftAccount == rightAccount {
				return items[i]["id"].(string) < items[j]["id"].(string)
			}
			return leftAccount < rightAccount
		}
		if direction == "desc" {
			return left > right
		}
		return left < right
	})
	var nextCursor any
	for _, token := range nextTokens {
		if token != "" {
			encoded, err := json.Marshal(mergedDriveCursor{AccountIDs: accountIDs, Query: search, PageSize: pageSize, OrderBy: orderBy, Direction: direction, Trashed: trashed, FoldersOnly: foldersOnly, PageTokens: nextTokens})
			if err != nil {
				writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to create the file cursor.")
				return
			}
			nextCursor, err = encryptOpaqueCursor(server.config.TokenEncryptionKey, "merged-drive-files", encoded)
			if err != nil {
				writeError(writer, http.StatusInternalServerError, "internal_error", "Unable to create the file cursor.")
				return
			}
			break
		}
	}
	if len(items) == 0 && len(warnings) > 0 {
		message := warnings[0].Message
		if warnings[0].AccountEmail != "" {
			message = warnings[0].AccountEmail + ": " + message
		}
		writeError(writer, http.StatusServiceUnavailable, warnings[0].Code, message)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"files": items, "nextCursor": nextCursor, "warnings": warnings, "fetchedAt": time.Now().UTC().Format(time.RFC3339)})
}

func (server *Server) fetchDriveFilePage(ctx context.Context, account dbqueries.DriveAccount, parentID, search, orderBy, direction string, pageSize int64, pageToken string, trashed, foldersOnly bool) (*drive.FileList, error) {
	service, err := server.driveService(ctx, account)
	if err != nil {
		return nil, err
	}
	driveQuery := "trashed = " + strconv.FormatBool(trashed)
	if search != "" {
		escaped := strings.ReplaceAll(strings.ReplaceAll(search, "\\", "\\\\"), "'", "\\'")
		driveQuery += " and name contains '" + escaped + "'"
	} else if parentID == "" && !trashed {
		driveQuery += " and 'root' in parents"
	} else if !trashed {
		escaped := strings.ReplaceAll(strings.ReplaceAll(parentID, "\\", "\\\\"), "'", "\\'")
		driveQuery += " and '" + escaped + "' in parents"
	}
	if foldersOnly {
		driveQuery += " and mimeType = 'application/vnd.google-apps.folder'"
	}
	order := orderBy
	if direction == "desc" {
		order += " desc"
	} else {
		order += " asc"
	}
	page, err := service.Files.List().Q(driveQuery).PageSize(pageSize).PageToken(pageToken).OrderBy(order).
		Fields("nextPageToken,files(id,name,mimeType,parents,size,modifiedTime,md5Checksum,webViewLink,trashed)").Context(ctx).Do()
	if err != nil {
		return nil, classifyDriveAPIError(err)
	}
	return page, nil
}

func (server *Server) mergedDriveWarning(ctx context.Context, account dbqueries.DriveAccount, err error) (mergedDriveWarning, bool) {
	switch err {
	case errDriveReconnect:
		_ = dbqueries.New(server.db).SetDriveAccountStatus(ctx, dbqueries.SetDriveAccountStatusParams{
			Status: "reconnect_required", StatusMessage: sql.NullString{String: "Google authorization expired. Reconnect this account.", Valid: true}, ID: account.ID,
		})
		return mergedDriveWarning{AccountID: account.ID, AccountEmail: account.Email, Code: "drive_reconnect_required", Message: "Reconnect this Google Drive account."}, false
	case errDriveRateLimited:
		return mergedDriveWarning{AccountID: account.ID, AccountEmail: account.Email, Code: "drive_rate_limited", Message: "Google Drive is temporarily rate limiting this account."}, false
	case errDriveCredential:
		_ = dbqueries.New(server.db).SetDriveAccountStatus(ctx, dbqueries.SetDriveAccountStatusParams{
			Status: "reconnect_required", StatusMessage: sql.NullString{String: "Saved credential cannot be decrypted. Reconnect this account.", Valid: true}, ID: account.ID,
		})
		return mergedDriveWarning{AccountID: account.ID, AccountEmail: account.Email, Code: "drive_reconnect_required", Message: "Reconnect this account; its saved credential cannot be decrypted."}, false
	default:
		return mergedDriveWarning{AccountID: account.ID, AccountEmail: account.Email, Code: "drive_unavailable", Message: "Unable to list this Google Drive account."}, false
	}
}

func (server *Server) cacheAndSerializeDriveFile(ctx context.Context, account dbqueries.DriveAccount, file *drive.File) (map[string]any, error) {
	parent := sql.NullString{}
	if len(file.Parents) > 0 {
		parent = sql.NullString{String: file.Parents[0], Valid: true}
	}
	size := sql.NullInt64{}
	if file.Size >= 0 && !strings.HasPrefix(file.MimeType, "application/vnd.google-apps.") {
		size = sql.NullInt64{Int64: file.Size, Valid: true}
	}
	checksum, webURL := sql.NullString{}, sql.NullString{}
	if file.Md5Checksum != "" {
		checksum = sql.NullString{String: file.Md5Checksum, Valid: true}
	}
	if file.WebViewLink != "" {
		webURL = sql.NullString{String: file.WebViewLink, Valid: true}
	}
	modified := file.ModifiedTime
	if modified == "" {
		modified = time.Now().UTC().Format(time.RFC3339)
	}
	if err := dbqueries.New(server.db).UpsertDriveFile(ctx, dbqueries.UpsertDriveFileParams{
		AccountID: account.ID, DriveFileID: file.Id, ParentID: parent, Name: file.Name, MimeType: file.MimeType,
		IsFolder: boolToInt64(file.MimeType == "application/vnd.google-apps.folder"), SizeBytes: size,
		ModifiedTime: modified, Md5Checksum: checksum, Trashed: boolToInt64(file.Trashed), WebViewUrl: webURL,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"id": file.Id, "accountId": account.ID, "accountEmail": account.Email, "parentId": nullableString(parent),
		"name": file.Name, "mimeType": file.MimeType, "isFolder": file.MimeType == "application/vnd.google-apps.folder",
		"sizeBytes": nullableInt64(size), "modifiedTime": modified, "md5Checksum": nullableString(checksum),
		"trashed": file.Trashed, "webViewUrl": nullableString(webURL)}, nil
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func boolToInt64(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

func nullableString(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}

func nullableInt64(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return nil
}

func (server *Server) validCSRF(request *http.Request) bool {
	session, ok := request.Context().Value(sessionKey).(auth.Session)
	return ok && session.ValidCSRF(request.Header.Get("X-CSRF-Token"))
}

func (server *Server) frontend(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.Header().Set("Allow", "GET, HEAD")
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	frontend, err := fs.Sub(web.Files, "dist")
	if err != nil {
		http.Error(writer, "frontend unavailable", http.StatusInternalServerError)
		return
	}
	file := request.URL.Path
	if file == "/" || file == "" {
		file = "/index.html"
	}
	if info, err := fs.Stat(frontend, strings.TrimPrefix(file, "/")); err != nil || info.IsDir() {
		if strings.HasPrefix(file, "/assets/") {
			http.NotFound(writer, request)
			return
		}
		file = "/index.html"
	}
	http.ServeFileFS(writer, request, frontend, strings.TrimPrefix(file, "/"))
}

func sessionCookie(request *http.Request) string {
	cookie, _ := request.Cookie("drivedeck_session")
	if cookie == nil {
		return ""
	}
	return cookie.Value
}
func setSessionCookie(writer http.ResponseWriter, token string, secure bool) {
	http.SetCookie(writer, &http.Cookie{Name: "drivedeck_session", Value: token, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: 86400})
}
func clearSessionCookie(writer http.ResponseWriter, secure bool) {
	http.SetCookie(writer, &http.Cookie{Name: "drivedeck_session", Value: "", Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: -1})
}
func decodeJSON(writer http.ResponseWriter, request *http.Request, target any) bool {
	mediaType, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		writeError(writer, http.StatusBadRequest, "invalid_json", "Expected application/json.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 16*1024))
	if err := decoder.Decode(target); err != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(writer, http.StatusBadRequest, "invalid_json", "Request body is invalid.")
		return false
	}
	return true
}
func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	json.NewEncoder(writer).Encode(value)
}
func writeError(writer http.ResponseWriter, status int, code, message string) {
	writeJSON(writer, status, map[string]string{"code": code, "message": message})
}
