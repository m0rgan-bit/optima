package auth

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "test-secret-that-is-at-least-32-characters-long"

func newManager(t *testing.T) *TokenManager {
	t.Helper()
	m, err := NewTokenManager(testSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestHashAndCheckPassword(t *testing.T) {
	hash, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if hash == "correct horse" {
		t.Fatal("hash must not equal the password")
	}
	if !CheckPassword(hash, "correct horse") {
		t.Error("correct password was rejected")
	}
	if CheckPassword(hash, "wrong password") {
		t.Error("wrong password was accepted")
	}
}

func TestHashIsSalted(t *testing.T) {
	h1, _ := HashPassword("same password")
	h2, _ := HashPassword("same password")
	if h1 == h2 {
		t.Error("two hashes of the same password must differ (random salt)")
	}
}

func TestHashPasswordTooLong(t *testing.T) {
	_, err := HashPassword(strings.Repeat("a", MaxPasswordBytes+1))
	if !errors.Is(err, ErrPasswordTooLong) {
		t.Errorf("err = %v, want ErrPasswordTooLong", err)
	}
}

func TestTokenRoundTrip(t *testing.T) {
	m := newManager(t)
	token, err := m.Issue(42)
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.Parse(token)
	if err != nil || id != 42 {
		t.Errorf("Parse = %d, %v; want 42, nil", id, err)
	}
}

func TestTokenExpired(t *testing.T) {
	m := newManager(t)
	base := time.Now()
	m.now = func() time.Time { return base }
	token, _ := m.Issue(1)

	m.now = func() time.Time { return base.Add(2 * time.Hour) } // токен живёт час
	if _, err := m.Parse(token); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("err = %v, want ErrInvalidToken", err)
	}
}

func TestTokenWrongSecret(t *testing.T) {
	token, _ := newManager(t).Issue(1)
	other, _ := NewTokenManager("another-secret-that-is-also-32-chars-long!!", time.Hour)
	if _, err := other.Parse(token); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("err = %v, want ErrInvalidToken", err)
	}
}

func TestTokenTamperedOrGarbage(t *testing.T) {
	m := newManager(t)
	token, _ := m.Issue(1)
	for name, bad := range map[string]string{
		"tampered signature": token + "x",
		"garbage":            "not-a-token",
		"empty":              "",
	} {
		if _, err := m.Parse(bad); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}

func TestTokenWithAlgNoneRejected(t *testing.T) {
	claims := jwt.RegisteredClaims{
		Subject:   "1",
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
	}
	forged, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newManager(t).Parse(forged); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("token with alg=none must be rejected, err = %v", err)
	}
}

func TestTokenWithoutExpirationRejected(t *testing.T) {
	noExp, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: "1"}).
		SignedString([]byte(testSecret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newManager(t).Parse(noExp); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("token without exp must be rejected, err = %v", err)
	}
}

func TestShortSecretRejected(t *testing.T) {
	if _, err := NewTokenManager("short", time.Hour); err == nil {
		t.Error("short secret must be rejected")
	}
}
