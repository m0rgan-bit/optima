package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m0rgan-bit/optima/internal/db"
)

const (
	maxImageBytes       = 5 << 20 // 5 МБ на файл
	maxImagesPerProduct = 10
	multipartOverhead   = 64 << 10 // запас на служебные части multipart-запроса
	uploadTimeout       = 30 * time.Second
)

// Допустимые форматы. Ключ — тип, определённый по СОДЕРЖИМОМУ файла.
var allowedImageTypes = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

// ImageStore — сведения о картинках в базе (подходит *db.Queries).
type ImageStore interface {
	CreateProductImage(ctx context.Context, arg db.CreateProductImageParams) (db.ProductImage, error)
	ListImagesForProducts(ctx context.Context, productIds []int64) ([]db.ProductImage, error)
	DeleteProductImage(ctx context.Context, arg db.DeleteProductImageParams) (string, error)
	ListProductImageKeys(ctx context.Context, productID int64) ([]string, error)
}

// FileStorage — хранилище самих файлов (подходит *storage.Storage, то есть MinIO).
type FileStorage interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Delete(ctx context.Context, key string) error
	URL(key string) string
}

func (h *productHandlers) uploadImage(w http.ResponseWriter, r *http.Request) {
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

	ctx, cancel := context.WithTimeout(r.Context(), uploadTimeout)
	defer cancel()

	// Права проверяем ДО чтения файла: чужому пользователю не даём даже загрузить данные.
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

	data, status, msg := readImageUpload(w, r)
	if msg != "" {
		writeError(w, status, msg)
		return
	}

	contentType := http.DetectContentType(data)
	ext, allowed := allowedImageTypes[contentType]
	if !allowed {
		writeError(w, http.StatusUnsupportedMediaType, "only JPEG, PNG and WebP images are allowed")
		return
	}

	name, err := randomName()
	if err != nil {
		h.log.Error("generate file name failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	key := fmt.Sprintf("products/%d/%s%s", productID, name, ext) // имя придумываем сами

	if err := h.files.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
		h.log.Error("upload to storage failed", "key", key, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	img, err := h.images.CreateProductImage(ctx, db.CreateProductImageParams{
		ProductID:   productID,
		ObjectKey:   key,
		ContentType: contentType,
		SizeBytes:   int64(len(data)),
		MaxImages:   maxImagesPerProduct,
	})
	if err != nil {
		h.removeFile(key) // запись в базу не удалась: убираем только что загруженный файл

		var pgErr *pgconn.PgError
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			writeError(w, http.StatusConflict, fmt.Sprintf("a product can have at most %d images", maxImagesPerProduct))
		case errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation:
			writeError(w, http.StatusNotFound, "product not found") // товар удалили, пока шла загрузка
		default:
			h.log.Error("save image record failed", "key", key, "err", err)
			writeError(w, http.StatusInternalServerError, "internal error")
		}
		return
	}

	writeJSON(w, http.StatusCreated, imageResponse{ID: img.ID, URL: h.files.URL(img.ObjectKey)})
}

// readImageUpload читает файл из поля "file" формы. Возвращает данные либо статус и текст ошибки.
func readImageUpload(w http.ResponseWriter, r *http.Request) ([]byte, int, string) {
	const tooLarge = "image must be at most 5 MB"

	r.Body = http.MaxBytesReader(w, r.Body, maxImageBytes+multipartOverhead)
	file, _, err := r.FormFile("file")
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }() // удаляем временные файлы
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			return nil, http.StatusRequestEntityTooLarge, tooLarge
		case errors.Is(err, http.ErrNotMultipart), errors.Is(err, http.ErrMissingFile):
			return nil, http.StatusBadRequest, `send the image as multipart/form-data in the "file" field`
		default:
			return nil, http.StatusBadRequest, "invalid upload"
		}
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxImageBytes+1))
	if err != nil {
		return nil, http.StatusBadRequest, "invalid upload"
	}
	if len(data) > maxImageBytes {
		return nil, http.StatusRequestEntityTooLarge, tooLarge
	}
	if len(data) == 0 {
		return nil, http.StatusBadRequest, "file is empty"
	}
	return data, 0, ""
}

func randomName() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// removeFile удаляет файл в фоновом контексте: запрос клиента к этому моменту мог уже отмениться.
func (h *productHandlers) removeFile(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.files.Delete(ctx, key); err != nil {
		h.log.Error("cleanup of uploaded file failed", "key", key, "err", err)
	}
}

// attachImages дописывает картинки к товарам одним запросом в базу.
func (h *productHandlers) attachImages(ctx context.Context, items []productResponse) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	rows, err := h.images.ListImagesForProducts(ctx, ids)
	if err != nil {
		return err
	}
	byProduct := make(map[int64][]imageResponse, len(items))
	for _, row := range rows {
		byProduct[row.ProductID] = append(byProduct[row.ProductID], imageResponse{ID: row.ID, URL: h.files.URL(row.ObjectKey)})
	}
	for i := range items {
		if imgs := byProduct[items[i].ID]; imgs != nil {
			items[i].Images = imgs
		}
	}
	return nil
}

// writeProduct отвечает одним товаром вместе с его картинками.
func (h *productHandlers) writeProduct(ctx context.Context, w http.ResponseWriter, status int, row db.GetProductRow) {
	items := []productResponse{toProductResponse(row)}
	if err := h.attachImages(ctx, items); err != nil {
		h.log.Error("load product images failed", "id", row.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, status, items[0])
}
