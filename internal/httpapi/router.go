// Package httpapi содержит HTTP-обработчики и маршруты.
package httpapi

import (
	"context"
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
	Users      UserStore
	Products   ProductStore
	Images     ImageStore
	Files      FileStorage
	Tokens     TokenService
	Log        *slog.Logger
}

// NewRouter возвращает обработчик со всеми маршрутами приложения.
func NewRouter(d Deps) http.Handler {
	mux := http.NewServeMux()
	ah := &authHandlers{users: d.Users, tokens: d.Tokens, log: d.Log}
	ph := &productHandlers{store: d.Products, images: d.Images, files: d.Files, log: d.Log}
	protected := requireAuth(d.Tokens)

	mux.HandleFunc("GET /health", health(d.DB))
	mux.HandleFunc("GET /api/categories", listCategories(d.Categories, d.Log))

	mux.HandleFunc("POST /api/auth/register", ah.register)
	mux.HandleFunc("POST /api/auth/login", ah.login)
	mux.Handle("GET /api/auth/me", protected(http.HandlerFunc(ah.me)))

	mux.HandleFunc("GET /api/products/{id}", ph.get)
	mux.Handle("POST /api/products", protected(http.HandlerFunc(ph.create)))
	mux.HandleFunc("GET /api/products", ph.list)
	mux.Handle("PUT /api/products/{id}", protected(http.HandlerFunc(ph.update)))
	mux.Handle("DELETE /api/products/{id}", protected(http.HandlerFunc(ph.delete)))
	mux.Handle("POST /api/products/{id}/images", protected(http.HandlerFunc(ph.uploadImage)))
	mux.Handle("DELETE /api/products/{id}/images/{imageId}", protected(http.HandlerFunc(ph.deleteImage)))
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
