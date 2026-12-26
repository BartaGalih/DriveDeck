package auth

import "testing"

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := hashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !verifyPassword("correct horse battery staple", hash) {
		t.Fatal("password did not verify")
	}
	if verifyPassword("wrong password", hash) {
		t.Fatal("wrong password verified")
	}
	if hash2, err := hashPassword("correct horse battery staple"); err != nil || hash2 == hash {
		t.Fatal("password hashes should use unique salts")
	}
}

func TestValidateNewPassword(t *testing.T) {
	if err := ValidateNewPassword("short"); err == nil {
		t.Fatal("expected short password rejection")
	}
	if err := ValidateNewPassword("this is a valid test password"); err != nil {
		t.Fatal(err)
	}
}
