package httpapi

import (
	"net/mail"
	"unicode/utf8"

	"github.com/m0rgan-bit/optima/internal/auth"
)

const (
	maxEmailLen    = 254
	minPasswordLen = 8
)

// validateEmail возвращает текст ошибки или пустую строку, если email годится.
func validateEmail(email string) string {
	if email == "" {
		return "email is required"
	}
	if len(email) > maxEmailLen {
		return "email is too long"
	}
	// Address == email отсекает варианты вида «Имя <a@b.c>»
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "email is invalid"
	}
	return ""
}

func validatePassword(password string) string {
	if utf8.RuneCountInString(password) < minPasswordLen {
		return "password must be at least 8 characters"
	}
	if len(password) > auth.MaxPasswordBytes {
		return "password must be at most 72 bytes"
	}
	return ""
}
