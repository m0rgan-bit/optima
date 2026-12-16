// Package httpapi содержит HTTP-обработчики и маршруты.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

// Pinger — всё, что умеет проверить связь с базой (подойдёт pgxpool.Pool).
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps — всё, что нужно обработчикам от внешнего мира.
type Deps struct {
	DB         Pinger
	Categories CategoryLister
	Log        *slog.Logger
}

// NewRouter возвращает обработчик со всеми маршрутами приложения.
func NewRouter(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", health(d.DB))
	mux.HandleFunc("GET /api/categories", listCategories(d.Categories, d.Log))
	return mux
}

func health(db Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
