package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m0rgan-bit/optima/internal/db"
)

const (
	maxTitleRunes       = 200
	maxDescriptionRunes = 5000
	maxPriceKopecks     = 10_000_000_000 // 100 млн рублей: защита от случайных нулей и переполнения

	foreignKeyViolation = "23503" // код ошибки PostgreSQL «нарушен внешний ключ»
)

// ProductStore — то, что нужно обработчикам товаров от слоя данных (подходит *db.Queries).
type ProductStore interface {
	CreateProduct(ctx context.Context, arg db.CreateProductParams) (int64, error)
	GetProduct(ctx context.Context, id int64) (db.GetProductRow, error)
	UpdateProduct(ctx context.Context, arg db.UpdateProductParams) (int64, error)
	DeleteProduct(ctx context.Context, arg db.DeleteProductParams) (int64, error)
	ListProducts(ctx context.Context, arg db.ListProductsParams) ([]db.ListProductsRow, error)
	CountProducts(ctx context.Context, arg db.CountProductsParams) (int64, error)
}

type productHandlers struct {
	store  ProductStore
	images ImageStore
	files  FileStorage
	log    *slog.Logger
}

// productInput — что клиент присылает при создании товара.
// Продавца здесь нет намеренно: им всегда становится владелец токена.
type productInput struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Price       int64  `json:"price"` // в копейках
	CategoryID  int64  `json:"category_id"`
}

type sellerResponse struct {
	ID int64 `json:"id"`
}

type imageResponse struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

type productResponse struct {
	ID          int64            `json:"id"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Price       int64            `json:"price"`
	Category    categoryResponse `json:"category"`
	Seller      sellerResponse   `json:"seller"`
	Images      []imageResponse  `json:"images"`
	CreatedAt   time.Time        `json:"created_at"`
}

func toProductResponse(p db.GetProductRow) productResponse {
	return productResponse{
		ID:          p.ID,
		Title:       p.Title,
		Description: p.Description,
		Price:       p.Price,
		Category:    categoryResponse{ID: p.CategoryID, Name: p.CategoryName},
		Seller:      sellerResponse{ID: p.SellerID},
		Images:      []imageResponse{}, // картинки подключим на этапе MinIO
		CreatedAt:   p.CreatedAt,
	}
}

// validateProduct чистит поля и возвращает текст ошибки или пустую строку.
func validateProduct(in *productInput) string {
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if hasInvalidText(in.Title) || hasInvalidText(in.Description) {
		return "text contains invalid characters"
	}

	if n := utf8.RuneCountInString(in.Title); n < 1 || n > maxTitleRunes {
		return fmt.Sprintf("title must be 1 to %d characters", maxTitleRunes)
	}
	if utf8.RuneCountInString(in.Description) > maxDescriptionRunes {
		return fmt.Sprintf("description must be at most %d characters", maxDescriptionRunes)
	}
	if in.Price < 0 || in.Price > maxPriceKopecks {
		return fmt.Sprintf("price must be between 0 and %d (in kopecks)", maxPriceKopecks)
	}
	if in.CategoryID <= 0 {
		return "category_id is required"
	}
	return ""
}

func (h *productHandlers) create(w http.ResponseWriter, r *http.Request) {
	userID, ok := userIDFromContext(r.Context())
	if !ok {
		unauthorized(w)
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

	id, err := h.store.CreateProduct(ctx, db.CreateProductParams{
		SellerID:    userID,
		CategoryID:  in.CategoryID,
		Title:       in.Title,
		Description: in.Description,
		Price:       in.Price,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
			switch pgErr.ConstraintName {
			case "products_category_id_fkey":
				writeError(w, http.StatusBadRequest, "category does not exist")
			default: // products_seller_id_fkey: пользователя с токена уже нет
				unauthorized(w)
			}
			return
		}
		h.log.Error("create product failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	product, err := h.store.GetProduct(ctx, id)
	if err != nil {
		h.log.Error("get created product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.Header().Set("Location", "/api/products/"+strconv.FormatInt(id, 10))
	writeJSON(w, http.StatusCreated, toProductResponse(product))
}

func (h *productHandlers) get(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid product id")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()

	product, err := h.store.GetProduct(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "product not found")
		return
	case err != nil:
		h.log.Error("get product failed", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.writeProduct(ctx, w, http.StatusOK, product)
}
