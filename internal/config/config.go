// Package config читает настройки приложения из переменных окружения.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

const minJWTSecretLen = 32

type Config struct {
	HTTPPort    string
	DatabaseURL string
	JWTSecret   string
	JWTTTL      time.Duration
}

// Load собирает настройки. Секреты (пароль от базы, ключ подписи токенов)
// обязательны и не имеют значений по умолчанию: в код они попадать не должны.
func Load() (Config, error) {
	port := getenv("HTTP_PORT", "8080")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return Config{}, fmt.Errorf("HTTP_PORT must be a number from 1 to 65535, got %q", port)
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}

	secret := os.Getenv("JWT_SECRET")
	if len(secret) < minJWTSecretLen {
		return Config{}, fmt.Errorf("JWT_SECRET is required and must be at least %d characters", minJWTSecretLen)
	}

	ttl, err := time.ParseDuration(getenv("JWT_TTL", "24h"))
	if err != nil || ttl <= 0 {
		return Config{}, fmt.Errorf("JWT_TTL must be a positive duration like 24h, got %q", getenv("JWT_TTL", "24h"))
	}

	return Config{HTTPPort: port, DatabaseURL: dbURL, JWTSecret: secret, JWTTTL: ttl}, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
