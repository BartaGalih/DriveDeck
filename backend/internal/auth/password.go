package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	passwordPrefix   = "$argon2id$v=19$m=65536,t=3,p=1$"
	MaxPasswordBytes = 1024
)

func ValidateNewPassword(password string) error {
	if len(password) > MaxPasswordBytes || utf8.RuneCountInString(password) < 12 || !utf8.ValidString(password) {
		return errors.New("use at least 12 characters and no more than 1024 UTF-8 bytes")
	}
	return nil
}

func hashPassword(password string) (string, error) {
	if len(password) == 0 || len(password) > MaxPasswordBytes || !utf8.ValidString(password) {
		return "", errors.New("password must contain between 1 and 1024 valid UTF-8 bytes")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	digest := argon2.IDKey([]byte(password), salt, 3, 65536, 1, 32)
	return passwordPrefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(digest), nil
}

func verifyPassword(password, encoded string) bool {
	if len(password) == 0 || len(password) > MaxPasswordBytes {
		return false
	}
	fields, ok := strings.CutPrefix(encoded, passwordPrefix)
	if !ok {
		return false
	}
	saltField, digestField, ok := strings.Cut(fields, "$")
	if !ok || len(saltField) != 22 || len(digestField) != 43 {
		return false
	}
	salt, saltErr := base64.RawStdEncoding.Strict().DecodeString(saltField)
	digest, digestErr := base64.RawStdEncoding.Strict().DecodeString(digestField)
	if saltErr != nil || digestErr != nil {
		return false
	}
	actual := argon2.IDKey([]byte(password), salt, 3, 65536, 1, 32)
	return subtle.ConstantTimeCompare(digest, actual) == 1
}
