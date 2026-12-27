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
	"strings"
	"sync"
	"time"

	"drivedeck/backend/internal/auth"
	"drivedeck/backend/internal/config"
	"drivedeck/backend/internal/database"
	"drivedeck/backend/web"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

type Server struct {
	db            *sql.DB
	config        config.Config
	store         *auth.Store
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
	return &Server{db: db, config: settings, store: store, loginAttempts: make(map[string]loginAttempt)}, nil
}

func (server *Server) Close() error { return server.db.Close() }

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
	url := server.config.GoogleOAuth.OAuth2Config().AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce)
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
	if request.URL.Query().Get("code") == "" {
		writeError(writer, http.StatusBadRequest, "missing_oauth_code", "Google did not return an authorization code.")
		return
	}
	http.Redirect(writer, request, "/?oauth=authorized", http.StatusFound)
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
