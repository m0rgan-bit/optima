// Package config читает настройки приложения из переменных окружения.
package config

import (
	"fmt"
	"os"
	"strconv"
)

type Config struct {
	HTTPPort string
}

// Load собирает настройки. Если переменная не задана, берётся значение по умолчанию.
func Load() (Config, error) {
	port := getenv("HTTP_PORT", "8080")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return Config{}, fmt.Errorf("HTTP_PORT must be a number from 1 to 65535, got %q", port)
	}
	return Config{HTTPPort: port}, nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
