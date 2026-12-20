package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/m0rgan-bit/optima/internal/db"
)

func (h *productHandlers) deleteImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := userIDFromContext(r.Context())
	if !ok {
		unauthorized(w)
		return
	}
	productID, ok := parseProductID(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid product id")
		return
	}
	imageID, err := strconv.ParseInt(r.PathValue("imageId"), 10, 64)
	if err != nil || imageID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid image id")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	product, err := h.store.GetProduct(ctx, productID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "product not found")
		return
	case err != nil:
		h.log.Error("get product failed", "id", productID, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if product.SellerID != userID {
		writeError(w, http.StatusForbidden, "you can only modify your own products")
		return
	}

	key, err := h.images.DeleteProductImage(ctx, db.DeleteProductImageParams{
		ID:        imageID,
		ProductID: productID,
		SellerID:  userID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "image not found")
		return
	case err != nil:
		h.log.Error("delete image record failed", "id", imageID, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	// Строки в базе уже нет. Если файл удалить не удалось, это попадёт в лог,
	// а клиент всё равно получит успех: для него картинки больше нет.
	h.removeFile(key)
	w.WriteHeader(http.StatusNoContent)
}
