// Package config читает настройки приложения из переменных окружения.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const minJWTSecretLen = 32

// правила S3: от 3 до 63 символов, маленькие латинские буквы, цифры и дефис
var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

type Config struct {
	HTTPPort    string
	DatabaseURL string
	JWTSecret   string
	JWTTTL      time.Duration

	MinIOEndpoint  string // host:port, без схемы
	MinIOAccessKey string
	MinIOSecretKey string
	MinIOBucket    string
	MinIOUseSSL    bool
	MinIOPublicURL string // адрес, по которому картинки открываются в браузере
}

// Load собирает настройки. Секреты (пароли, ключ подписи токенов) обязательны
// и не имеют значений по умолчанию: в код они попадать не должны.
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

	ttlRaw := getenv("JWT_TTL", "24h")
	ttl, err := time.ParseDuration(ttlRaw)
	if err != nil || ttl <= 0 {
		return Config{}, fmt.Errorf("JWT_TTL must be a positive duration like 24h, got %q", ttlRaw)
	}

	endpoint := getenv("MINIO_ENDPOINT", "localhost:9000")
	if strings.Contains(endpoint, "://") {
		return Config{}, fmt.Errorf("MINIO_ENDPOINT must be host:port without http://, got %q", endpoint)
	}
	accessKey, secretKey := os.Getenv("MINIO_ROOT_USER"), os.Getenv("MINIO_ROOT_PASSWORD")
	if accessKey == "" || secretKey == "" {
		return Config{}, fmt.Errorf("MINIO_ROOT_USER and MINIO_ROOT_PASSWORD are required")
	}
	bucket := getenv("MINIO_BUCKET", "optima-images")
	if !bucketNameRe.MatchString(bucket) {
		return Config{}, fmt.Errorf("MINIO_BUCKET must be 3-63 chars: lowercase letters, digits, hyphens; got %q", bucket)
	}
	useSSL, err := strconv.ParseBool(getenv("MINIO_USE_SSL", "false"))
	if err != nil {
		return Config{}, fmt.Errorf("MINIO_USE_SSL must be true or false")
	}

	return Config{
		HTTPPort:       port,
		DatabaseURL:    dbURL,
		JWTSecret:      secret,
		JWTTTL:         ttl,
		MinIOEndpoint:  endpoint,
		MinIOAccessKey: accessKey,
		MinIOSecretKey: secretKey,
		MinIOBucket:    bucket,
		MinIOUseSSL:    useSSL,
		MinIOPublicURL: strings.TrimRight(getenv("MINIO_PUBLIC_URL", "http://localhost:9000"), "/"),
	}, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
