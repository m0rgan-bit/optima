package httpapi

import (
	"strings"
	"unicode/utf8"
)

// hasInvalidText сообщает, что строка не годится для хранения как текст:
//   - невалидный UTF-8 или символ замены U+FFFD (так Go помечает испорченные байты при чтении JSON);
//   - нулевой символ: PostgreSQL не умеет хранить его в текстовых полях.
func hasInvalidText(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError) || strings.ContainsRune(s, 0)
}
