package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	keyBytes := [32]byte{1, 2, 3}
	settings, err := load(mapEnvironment(map[string]string{
		"DRIVEDECK_TOKEN_ENCRYPTION_KEY": base64.StdEncoding.EncodeToString(keyBytes[:]),
	}))
	if err != nil {
		t.Fatal(err)
	}
	if settings.DatabasePath != "/data/drivedeck.db" || !settings.SecureCookies || settings.GoogleOAuth != nil {
		t.Fatal("expected the production database path, secure cookies, and OAuth disabled")
	}
	if settings.TokenEncryptionKey != keyBytes {
		t.Fatal("encryption key was not decoded")
	}
}

func TestLoadLocalDevelopment(t *testing.T) {
	const redirectURI = "http://127.0.0.1:8080/api/v1/drive/accounts/connect/callback"
	settings, err := load(mapEnvironment(map[string]string{
		"DRIVEDECK_DATABASE_PATH":           "local.sqlite",
		"DRIVEDECK_COOKIE_MODE":             "local",
		"DRIVEDECK_TOKEN_ENCRYPTION_KEY":    testKey(32),
		"DRIVEDECK_GOOGLE_CLIENT_ID":        "test-client",
		"DRIVEDECK_GOOGLE_CLIENT_SECRET":    "test-secret",
		"DRIVEDECK_GOOGLE_REDIRECT_URI":     redirectURI,
		"DRIVEDECK_GOOGLE_CONSENT_AUDIENCE": "external",
		"DRIVEDECK_GOOGLE_APP_STATUS":       "production",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if settings.DatabasePath != "local.sqlite" || settings.SecureCookies {
		t.Fatal("expected configured database path and local cookie mode")
	}
	wantOAuth := GoogleOAuth{ClientID: "test-client", ClientSecret: "test-secret", RedirectURI: redirectURI, ConsentAudience: "external", AppStatus: "production"}
	if settings.GoogleOAuth == nil || *settings.GoogleOAuth != wantOAuth {
		t.Fatal("OAuth configuration did not match the environment")
	}
}

func TestLoadProductionOAuth(t *testing.T) {
	settings, err := load(mapEnvironment(map[string]string{
		"DRIVEDECK_TOKEN_ENCRYPTION_KEY":    testKey(32),
		"DRIVEDECK_GOOGLE_CLIENT_ID":        "test-client",
		"DRIVEDECK_GOOGLE_CLIENT_SECRET":    "test-secret",
		"DRIVEDECK_GOOGLE_REDIRECT_URI":     "https://drive.example.com/api/v1/drive/accounts/connect/callback",
		"DRIVEDECK_GOOGLE_CONSENT_AUDIENCE": "external",
		"DRIVEDECK_GOOGLE_APP_STATUS":       "production",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !settings.SecureCookies || settings.GoogleOAuth == nil {
		t.Fatal("expected secure cookies and OAuth enabled")
	}
}

func TestLoadRejectsInvalidSettings(t *testing.T) {
	const keyName = "DRIVEDECK_TOKEN_ENCRYPTION_KEY"
	const redirectName = "DRIVEDECK_GOOGLE_REDIRECT_URI"
	const invalidSecret = "not-a-key%"
	const callback = "/api/v1/drive/accounts/connect/callback"
	for _, test := range []struct {
		name      string
		overrides map[string]string
		field     string
	}{
		{name: "missing key", field: keyName},
		{name: "empty key", overrides: map[string]string{keyName: ""}, field: keyName},
		{name: "malformed key", overrides: map[string]string{keyName: invalidSecret}, field: keyName},
		{name: "short decoded key", overrides: map[string]string{keyName: testKey(31)}, field: keyName},
		{name: "long decoded key", overrides: map[string]string{keyName: testKey(33)}, field: keyName},
		{name: "key with newline", overrides: map[string]string{keyName: testKey(32) + "\n"}, field: keyName},
		{name: "invalid cookie mode", overrides: map[string]string{"DRIVEDECK_COOKIE_MODE": "remote"}, field: "DRIVEDECK_COOKIE_MODE"},
		{name: "blank database path", overrides: map[string]string{"DRIVEDECK_DATABASE_PATH": " "}, field: "DRIVEDECK_DATABASE_PATH"},
		{name: "partial OAuth", overrides: map[string]string{"DRIVEDECK_GOOGLE_CLIENT_ID": "test-client"}, field: "DRIVEDECK_GOOGLE_CLIENT_SECRET"},
		{name: "missing consent audience", overrides: map[string]string{"DRIVEDECK_GOOGLE_CLIENT_ID": "test-client", "DRIVEDECK_GOOGLE_CLIENT_SECRET": "test-secret", redirectName: "https://drive.example.com" + callback, "DRIVEDECK_GOOGLE_APP_STATUS": "production"}, field: "DRIVEDECK_GOOGLE_CONSENT_AUDIENCE"},
		{name: "wrong consent audience", overrides: map[string]string{"DRIVEDECK_GOOGLE_CLIENT_ID": "test-client", "DRIVEDECK_GOOGLE_CLIENT_SECRET": "test-secret", redirectName: "https://drive.example.com" + callback, "DRIVEDECK_GOOGLE_CONSENT_AUDIENCE": "internal", "DRIVEDECK_GOOGLE_APP_STATUS": "production"}, field: "DRIVEDECK_GOOGLE_CONSENT_AUDIENCE"},
		{name: "wrong app status", overrides: map[string]string{"DRIVEDECK_GOOGLE_CLIENT_ID": "test-client", "DRIVEDECK_GOOGLE_CLIENT_SECRET": "test-secret", redirectName: "https://drive.example.com" + callback, "DRIVEDECK_GOOGLE_CONSENT_AUDIENCE": "external", "DRIVEDECK_GOOGLE_APP_STATUS": "testing"}, field: "DRIVEDECK_GOOGLE_APP_STATUS"},
		{name: "non-HTTPS production callback", overrides: map[string]string{redirectName: "http://localhost" + callback}, field: redirectName},
		{name: "remote local callback", overrides: map[string]string{"DRIVEDECK_COOKIE_MODE": "local", redirectName: "http://drive.example.com" + callback}, field: redirectName},
		{name: "wrong callback path", overrides: map[string]string{redirectName: "https://drive.example.com/callback"}, field: redirectName},
		{name: "callback query", overrides: map[string]string{redirectName: "https://drive.example.com" + callback + "?secret=" + invalidSecret}, field: redirectName},
		{name: "malformed callback", overrides: map[string]string{redirectName: "https://" + invalidSecret}, field: redirectName},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := make(map[string]string)
			if test.name != "missing key" {
				env[keyName] = testKey(32)
			}
			if _, hasRedirect := test.overrides[redirectName]; hasRedirect && test.name != "missing consent audience" {
				env["DRIVEDECK_GOOGLE_CLIENT_ID"] = "test-client"
				env["DRIVEDECK_GOOGLE_CLIENT_SECRET"] = "test-secret"
				env["DRIVEDECK_GOOGLE_CONSENT_AUDIENCE"] = "external"
				env["DRIVEDECK_GOOGLE_APP_STATUS"] = "production"
			}
			for name, value := range test.overrides {
				env[name] = value
			}
			_, err := load(mapEnvironment(env))
			if err == nil || !strings.Contains(err.Error(), test.field) {
				t.Fatal("expected an error identifying " + test.field)
			}
			if strings.Contains(err.Error(), invalidSecret) || strings.Contains(err.Error(), "test-secret") {
				t.Fatal("configuration error exposed a secret")
			}
		})
	}
}

func TestBootstrapPassword(t *testing.T) {
	const name = "DRIVEDECK_INITIAL_PASSWORD"
	t.Setenv(name, "")
	if _, err := BootstrapPassword(false); err == nil || !strings.Contains(err.Error(), name) {
		t.Fatal("expected a missing initial password to prevent first startup")
	}
	if password, err := BootstrapPassword(true); err != nil || password != "" {
		t.Fatal("an existing password hash must allow startup with no initial password")
	}
	t.Setenv(name, " test-only-password ")
	if password, err := BootstrapPassword(false); err != nil || password != " test-only-password " {
		t.Fatal("expected the initial password without modification")
	}
	if password, err := BootstrapPassword(true); err != nil || password != "" {
		t.Fatal("an existing password hash must make the initial password irrelevant")
	}
}

func mapEnvironment(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, exists := env[name]
		return value, exists
	}
}

func testKey(length int) string {
	return base64.StdEncoding.EncodeToString(make([]byte, length))
}
