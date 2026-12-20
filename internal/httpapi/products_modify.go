package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m0rgan-bit/optima/internal/db"
)

func parseProductID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (h *productHandlers) update(w http.ResponseWriter, r *http.Request) {
	userID, ok := userIDFromContext(r.Context())
	if !ok {
		unauthorized(w)
		return
	}
	id, ok := parseProductID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid product id")
		return
	}

	var in productInput
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if msg := validateProduct(&in); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	changed, err := h.store.UpdateProduct(ctx, db.UpdateProductParams{
		ID:          id,
		SellerID:    userID,
		CategoryID:  in.CategoryID,
		Title:       in.Title,
		Description: in.Description,
		Price:       in.Price,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
			writeError(w, http.StatusBadRequest, "category does not exist")
			return
		}
		h.log.Error("update product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if changed == 0 {
		h.notFoundOrForbidden(ctx, w, id)
		return
	}

	product, err := h.store.GetProduct(ctx, id)
	if err != nil {
		h.log.Error("get updated product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeProduct(ctx, w, http.StatusOK, product)
}

func (h *productHandlers) delete(w http.ResponseWriter, r *http.Request) {
	userID, ok := userIDFromContext(r.Context())
	if !ok {
		unauthorized(w)
		return
	}
	id, ok := parseProductID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid product id")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	// Ключи файлов собираем ДО удаления товара: строки о картинках удалятся вместе с ним.
	keys, err := h.images.ListProductImageKeys(ctx, id)
	if err != nil {
		h.log.Error("list image keys failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	deleted, err := h.store.DeleteProduct(ctx, db.DeleteProductParams{ID: id, SellerID: userID})
	if err != nil {
		h.log.Error("delete product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if deleted == 0 {
		h.notFoundOrForbidden(ctx, w, id)
		return
	}
	// Строки о картинках удалила база (ON DELETE CASCADE), а файлы в MinIO удаляем сами.
	for _, key := range keys {
		h.removeFile(key)
	}
	w.WriteHeader(http.StatusNoContent)
}

// notFoundOrForbidden вызывается, когда запрос с условием «id И продавец» ничего не затронул:
// различаем «товара нет» (404) и «товар есть, но чужой» (403).
func (h *productHandlers) notFoundOrForbidden(ctx context.Context, w http.ResponseWriter, id int64) {
	_, err := h.store.GetProduct(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "product not found")
	case err != nil:
		h.log.Error("get product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeError(w, http.StatusForbidden, "you can only modify your own products")
	}
}
