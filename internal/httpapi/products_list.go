package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/m0rgan-bit/optima/internal/db"
)

const (
	defaultPerPage = 20
	maxPerPage     = 100
	maxPage        = 1_000_000 // защита от гигантского OFFSET и переполнения
	maxSearchRunes = 100
)

type productListResponse struct {
	Items      []productResponse `json:"items"`
	Page       int               `json:"page"`
	PerPage    int               `json:"per_page"`
	Total      int64             `json:"total"`
	TotalPages int64             `json:"total_pages"`
}

// productFilter — необязательные условия отбора. nil значит «условие не задано».
type productFilter struct {
	TitlePattern *string
	CategoryID   *int64
	MinPrice     *int64
	MaxPrice     *int64
}

// likePattern превращает текст пользователя в шаблон для ILIKE: «%текст%».
// Служебные символы \ % _ внутри текста экранируются, чтобы поиск «%» искал знак процента,
// а не вообще всё подряд.
func likePattern(s string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
	return "%" + escaped + "%"
}

func parsePrice(name, raw string) (*int64, string) {
	if raw == "" {
		return nil, ""
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > maxPriceKopecks {
		return nil, name + " must be a number of kopecks from 0 to " + strconv.FormatInt(maxPriceKopecks, 10)
	}
	return &n, ""
}

// parseFilter читает ?q=&category_id=&min_price=&max_price=. Неверное значение — ошибка 400,
// а не молчаливая замена: клиент должен узнать, что он ошибся.
func parseFilter(q url.Values) (productFilter, string) {
	var f productFilter

	if s := strings.TrimSpace(q.Get("q")); s != "" {
		if hasInvalidText(s) {
			return f, "q contains invalid characters"
		}
		if utf8.RuneCountInString(s) > maxSearchRunes {
			return f, "q must be at most 100 characters"
		}
		p := likePattern(s)
		f.TitlePattern = &p
	}

	if raw := q.Get("category_id"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			return f, "category_id must be a positive number"
		}
		f.CategoryID = &n
	}

	var msg string
	if f.MinPrice, msg = parsePrice("min_price", q.Get("min_price")); msg != "" {
		return f, msg
	}
	if f.MaxPrice, msg = parsePrice("max_price", q.Get("max_price")); msg != "" {
		return f, msg
	}
	if f.MinPrice != nil && f.MaxPrice != nil && *f.MinPrice > *f.MaxPrice {
		return f, "min_price must not be greater than max_price"
	}
	return f, ""
}

// parsePagination читает ?page=&per_page=.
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
	query := r.URL.Query()

	page, perPage, msg := parsePagination(query)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	f, msg := parseFilter(query)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	total, err := h.store.CountProducts(ctx, db.CountProductsParams{
		TitlePattern: f.TitlePattern,
		CategoryID:   f.CategoryID,
		MinPrice:     f.MinPrice,
		MaxPrice:     f.MaxPrice,
	})
	if err != nil {
		h.log.Error("count products failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	rows, err := h.store.ListProducts(ctx, db.ListProductsParams{
		TitlePattern: f.TitlePattern,
		CategoryID:   f.CategoryID,
		MinPrice:     f.MinPrice,
		MaxPrice:     f.MaxPrice,
		PageLimit:    int32(perPage),
		PageOffset:   int32((page - 1) * perPage),
	})
	if err != nil {
		h.log.Error("list products failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	items := make([]productResponse, 0, len(rows)) // пустой список в JSON должен быть [], а не null
	for _, row := range rows {
		// ListProductsRow и GetProductRow состоят из одних и тех же полей
		items = append(items, toProductResponse(db.GetProductRow(row)))
	}

	if err := h.attachImages(ctx, items); err != nil {
		h.log.Error("load product images failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	writeJSON(w, http.StatusOK, productListResponse{
		Items:      items,
		Page:       page,
		PerPage:    perPage,
		Total:      total,
		TotalPages: (total + int64(perPage) - 1) / int64(perPage),
	})
}
