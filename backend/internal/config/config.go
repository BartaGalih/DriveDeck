package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"golang.org/x/oauth2"
)

type Config struct {
	DatabasePath       string
	SecureCookies      bool
	GoogleOAuth        *GoogleOAuth
	TokenEncryptionKey [32]byte
}

type GoogleOAuth struct {
	ClientID        string
	ClientSecret    string
	RedirectURI     string
	ConsentAudience string
	AppStatus       string
}

const GoogleDriveScope = "https://www.googleapis.com/auth/drive"

func (oauth GoogleOAuth) OAuth2Config() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     oauth.ClientID,
		ClientSecret: oauth.ClientSecret,
		RedirectURL:  oauth.RedirectURI,
		Endpoint: oauth2.Endpoint{
			AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL: "https://oauth2.googleapis.com/token",
		},
		Scopes: []string{GoogleDriveScope},
	}
}

func Load() (Config, error) {
	return load(os.LookupEnv)
}

func BootstrapPassword(hasPasswordHash bool) (string, error) {
	if hasPasswordHash {
		return "", nil
	}
	password := os.Getenv("DRIVEDECK_INITIAL_PASSWORD")
	if password == "" {
		return "", errors.New("DRIVEDECK_INITIAL_PASSWORD is required when no owner password hash exists")
	}
	return password, nil
}

type environment func(string) (string, bool)

func (lookup environment) get(name string) string {
	value, _ := lookup(name)
	return value
}

func load(lookup environment) (Config, error) {
	settings := Config{DatabasePath: "/data/drivedeck.db", SecureCookies: true}
	if path, exists := lookup("DRIVEDECK_DATABASE_PATH"); exists {
		if strings.TrimSpace(path) == "" {
			return Config{}, errors.New("DRIVEDECK_DATABASE_PATH must not be blank")
		}
		settings.DatabasePath = path
	}

	switch lookup.get("DRIVEDECK_COOKIE_MODE") {
	case "", "secure":
	case "local":
		settings.SecureCookies = false
	default:
		return Config{}, errors.New("DRIVEDECK_COOKIE_MODE must be secure or local")
	}

	encodedKey := lookup.get("DRIVEDECK_TOKEN_ENCRYPTION_KEY")
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != len(settings.TokenEncryptionKey) || base64.StdEncoding.EncodeToString(key) != encodedKey {
		return Config{}, errors.New("DRIVEDECK_TOKEN_ENCRYPTION_KEY must contain 32 bytes in standard padded base64")
	}
	copy(settings.TokenEncryptionKey[:], key)

	settings.GoogleOAuth, err = loadGoogleOAuth(lookup, settings.SecureCookies)
	if err != nil {
		return Config{}, err
	}
	return settings, nil
}

func loadGoogleOAuth(lookup environment, secureCookies bool) (*GoogleOAuth, error) {
	const (
		clientIDName     = "DRIVEDECK_GOOGLE_CLIENT_ID"
		clientSecretName = "DRIVEDECK_GOOGLE_CLIENT_SECRET"
		redirectURIName  = "DRIVEDECK_GOOGLE_REDIRECT_URI"
		audienceName     = "DRIVEDECK_GOOGLE_CONSENT_AUDIENCE"
		statusName       = "DRIVEDECK_GOOGLE_APP_STATUS"
		callbackPath     = "/api/v1/drive/accounts/connect/callback"
	)
	settings := GoogleOAuth{
		ClientID:        lookup.get(clientIDName),
		ClientSecret:    lookup.get(clientSecretName),
		RedirectURI:     lookup.get(redirectURIName),
		ConsentAudience: lookup.get(audienceName),
		AppStatus:       lookup.get(statusName),
	}
	if settings == (GoogleOAuth{}) {
		return nil, nil
	}
	for _, setting := range []struct{ name, value string }{
		{clientIDName, settings.ClientID},
		{clientSecretName, settings.ClientSecret},
		{redirectURIName, settings.RedirectURI},
		{audienceName, settings.ConsentAudience},
		{statusName, settings.AppStatus},
	} {
		if strings.TrimSpace(setting.value) == "" {
			return nil, fmt.Errorf("%s is required when Google OAuth is configured", setting.name)
		}
	}
	if settings.ConsentAudience != "external" {
		return nil, fmt.Errorf("%s must be external", audienceName)
	}
	if settings.AppStatus != "production" {
		return nil, fmt.Errorf("%s must be production", statusName)
	}

	redirect, err := url.Parse(settings.RedirectURI)
	if err != nil || redirect.Hostname() == "" || redirect.User != nil || redirect.EscapedPath() != callbackPath ||
		redirect.ForceQuery || redirect.RawQuery != "" || strings.Contains(settings.RedirectURI, "#") {
		return nil, fmt.Errorf("%s must be an absolute callback URL ending in %s, with no credentials, query, or fragment", redirectURIName, callbackPath)
	}
	if secureCookies && redirect.Scheme != "https" {
		return nil, fmt.Errorf("%s must use HTTPS with secure cookies", redirectURIName)
	}
	if !secureCookies && ((redirect.Scheme != "http" && redirect.Scheme != "https") || !isLoopback(redirect.Hostname())) {
		return nil, fmt.Errorf("%s must use HTTP or HTTPS on a loopback host in local mode", redirectURIName)
	}
	return &settings, nil
}

func isLoopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}
