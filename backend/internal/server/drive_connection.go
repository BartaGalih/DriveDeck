package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"drivedeck/backend/internal/database/dbqueries"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

var (
	errDriveAuthorization = errors.New("Google authorization did not provide usable credentials")
	errDriveProfile       = errors.New("unable to read Google Drive account details")
	errDriveReconnect     = errors.New("Google Drive account requires reconnection")
	errDriveRateLimited   = errors.New("Google Drive is rate limited")
	errDriveUnavailable   = errors.New("Google Drive is unavailable")
	errDriveAPIDisabled   = errors.New("Google Drive API is not enabled")
	errDriveCredential    = errors.New("saved Google Drive credential is unavailable")
)

type refreshingDriveTokenSource struct {
	source  oauth2.TokenSource
	onError func()
}

func (source refreshingDriveTokenSource) Token() (*oauth2.Token, error) {
	token, err := source.source.Token()
	if err != nil && source.onError != nil {
		source.onError()
		return nil, errDriveReconnect
	}
	return token, err
}

func (server *Server) driveService(ctx context.Context, account dbqueries.DriveAccount) (*drive.Service, error) {
	if server.config.GoogleOAuth == nil {
		return nil, errDriveUnavailable
	}
	refreshToken, err := decryptDriveRefreshToken(server.config.TokenEncryptionKey, account.GoogleAccountID, account.RefreshTokenCiphertext, account.RefreshTokenNonce)
	if err != nil {
		return nil, errDriveCredential
	}
	baseSource := server.config.GoogleOAuth.OAuth2Config().TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken, TokenType: "Bearer"})
	tokenSource := refreshingDriveTokenSource{
		source: baseSource,
		onError: func() {
			_ = dbqueries.New(server.db).SetDriveAccountStatus(context.WithoutCancel(ctx), dbqueries.SetDriveAccountStatusParams{
				Status: "reconnect_required", StatusMessage: sql.NullString{String: "Google authorization expired. Reconnect this account.", Valid: true}, ID: account.ID,
			})
		},
	}
	service, err := drive.NewService(ctx, option.WithHTTPClient(oauth2.NewClient(ctx, tokenSource)), option.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		return nil, errDriveUnavailable
	}
	return service, nil
}

func classifyDriveAPIError(err error) error {
	if errors.Is(err, errDriveReconnect) {
		return errDriveReconnect
	}
	var apiError *googleapi.Error
	if !errors.As(err, &apiError) {
		return errDriveUnavailable
	}
	for _, detail := range apiError.Errors {
		switch detail.Reason {
		case "rateLimitExceeded", "userRateLimitExceeded", "sharingRateLimitExceeded":
			return errDriveRateLimited
		case "authError", "invalidCredentials", "insufficientPermissions":
			return errDriveReconnect
		case "accessNotConfigured", "serviceDisabled":
			return errDriveAPIDisabled
		}
	}
	switch apiError.Code {
	case http.StatusTooManyRequests:
		return errDriveRateLimited
	case http.StatusUnauthorized:
		return errDriveReconnect
	default:
		return errDriveUnavailable
	}
}

func (server *Server) connectDriveAccount(ctx context.Context, code string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	token, err := server.config.GoogleOAuth.OAuth2Config().Exchange(ctx, code)
	if err != nil || token.RefreshToken == "" || !token.Valid() {
		return errDriveAuthorization
	}
	client := oauth2.NewClient(ctx, oauth2.StaticTokenSource(token))
	service, err := drive.NewService(ctx, option.WithHTTPClient(client), option.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		return errDriveProfile
	}
	about, err := service.About.Get().Fields("user(permissionId,emailAddress),storageQuota(usage,limit)").Context(ctx).Do()
	if err != nil || about.User == nil || about.User.PermissionId == "" || about.User.EmailAddress == "" {
		return errDriveProfile
	}

	account := dbqueries.UpsertDriveAccountParams{
		ID:              uuid.NewString(),
		GoogleAccountID: about.User.PermissionId,
		Email:           about.User.EmailAddress,
	}
	if quota := about.StorageQuota; quota != nil {
		account.StorageUsedBytes = sql.NullInt64{Int64: quota.Usage, Valid: true}
		if quota.Limit > 0 {
			account.StorageLimitBytes = sql.NullInt64{Int64: quota.Limit, Valid: true}
		}
	}
	account.RefreshTokenCiphertext, account.RefreshTokenNonce, err = encryptDriveRefreshToken(server.config.TokenEncryptionKey, account.GoogleAccountID, token.RefreshToken)
	if err != nil {
		return err
	}
	return dbqueries.New(server.db).UpsertDriveAccount(ctx, account)
}

func encryptDriveRefreshToken(key [32]byte, googleAccountID, refreshToken string) (ciphertext, nonce []byte, err error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return gcm.Seal(nil, nonce, []byte(refreshToken), []byte(googleAccountID)), nonce, nil
}

func decryptDriveRefreshToken(key [32]byte, googleAccountID string, ciphertext, nonce []byte) (string, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(googleAccountID))
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

func encryptOpaqueCursor(key [32]byte, accountID string, payload []byte) (string, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, payload, []byte(accountID))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func decryptOpaqueCursor(key [32]byte, accountID, cursor string) ([]byte, error) {
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("invalid cursor")
	}
	nonce, ciphertext := sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():]
	return gcm.Open(nil, nonce, ciphertext, []byte(accountID))
}
