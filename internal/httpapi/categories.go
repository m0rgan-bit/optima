package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/m0rgan-bit/optima/internal/db"
)

// CategoryLister — то, что нужно обработчику от слоя данных.
// Сгенерированный sqlc-тип *db.Queries подходит под этот интерфейс.
type CategoryLister interface {
	ListCategories(ctx context.Context) ([]db.Category, error)
}

// categoryResponse — то, что видит клиент API. Это отдельный тип, а не db.Category:
// формат ответа API не должен зависеть от устройства таблиц.
type categoryResponse struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func listCategories(lister CategoryLister, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		rows, err := lister.ListCategories(ctx)
		if err != nil {
			log.Error("list categories failed", "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}

		out := make([]categoryResponse, 0, len(rows))
		for _, c := range rows {
			out = append(out, categoryResponse{ID: c.ID, Name: c.Name})
		}
		writeJSON(w, http.StatusOK, out)
	}
}
