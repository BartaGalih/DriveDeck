package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"drivedeck/backend/internal/config"
)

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

func newClient(t *testing.T, handler http.Handler) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, Transport: roundTripTransport{handler: handler}}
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
	requestURL := &url.URL{Scheme: "http", Host: "drivedeck.test", Path: path}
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
