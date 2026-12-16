package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/m0rgan-bit/optima/internal/db"
)

const (
	defaultPerPage = 20
	maxPerPage     = 100
	maxPage        = 1_000_000 // защита от гигантского OFFSET и переполнения
)

type productListResponse struct {
	Items      []productResponse `json:"items"`
	Page       int               `json:"page"`
	PerPage    int               `json:"per_page"`
	Total      int64             `json:"total"`
	TotalPages int64             `json:"total_pages"`
}

// parsePagination читает ?page=&per_page=. Неверное значение — ошибка, а не молчаливая замена.
func parsePagination(q url.Values) (page, perPage int, errMsg string) {
	page, perPage = 1, defaultPerPage

	if v := q.Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPage {
			return 0, 0, "page must be a number from 1 to 1000000"
		}
		page = n
	}
	if v := q.Get("per_page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPerPage {
			return 0, 0, "per_page must be a number from 1 to 100"
		}
		perPage = n
	}
	return page, perPage, ""
}

func (h *productHandlers) list(w http.ResponseWriter, r *http.Request) {
	page, perPage, msg := parsePagination(r.URL.Query())
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	total, err := h.store.CountProducts(ctx)
	if err != nil {
		h.log.Error("count products failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	rows, err := h.store.ListProducts(ctx, db.ListProductsParams{
		PageLimit:  int32(perPage),
		PageOffset: int32((page - 1) * perPage),
	})
	if err != nil {
		h.log.Error("list products failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	items := make([]productResponse, 0, len(rows)) // пустой список в JSON должен быть [], а не null
	for _, row := range rows {
		// ListProductsRow и GetProductRow состоят из одних и тех же полей, поэтому типы конвертируются напрямую
		items = append(items, toProductResponse(db.GetProductRow(row)))
	}

	writeJSON(w, http.StatusOK, productListResponse{
		Items:      items,
		Page:       page,
		PerPage:    perPage,
		Total:      total,
		TotalPages: (total + int64(perPage) - 1) / int64(perPage),
	})
}
