package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m0rgan-bit/optima/internal/db"
)

// ---- заглушки вместо базы и MinIO ----

type fakeImages struct {
	rows []db.ProductImage
	next int64
	err  error
}

func (f *fakeImages) CreateProductImage(_ context.Context, a db.CreateProductImageParams) (db.ProductImage, error) {
	if f.err != nil {
		return db.ProductImage{}, f.err
	}
	var count int64
	for _, r := range f.rows {
		if r.ProductID == a.ProductID {
			count++
		}
	}
	if count >= a.MaxImages { // так ведёт себя наш SQL: при достигнутом лимите строк нет
		return db.ProductImage{}, pgx.ErrNoRows
	}
	f.next++
	row := db.ProductImage{
		ID: f.next, ProductID: a.ProductID, ObjectKey: a.ObjectKey,
		ContentType: a.ContentType, SizeBytes: a.SizeBytes, CreatedAt: time.Now(),
	}
	f.rows = append(f.rows, row)
	return row, nil
}

func (f *fakeImages) ListImagesForProducts(_ context.Context, ids []int64) ([]db.ProductImage, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []db.ProductImage
	for _, r := range f.rows {
		for _, id := range ids {
			if r.ProductID == id {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

type fakeFiles struct {
	objects      map[string][]byte
	contentTypes map[string]string
	putErr       error
	delErr       error
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{objects: map[string][]byte{}, contentTypes: map[string]string{}}
}

func (f *fakeFiles) Put(_ context.Context, key string, r io.Reader, _ int64, contentType string) error {
	if f.putErr != nil {
		return f.putErr
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.objects[key] = data
	f.contentTypes[key] = contentType
	return nil
}

func (f *fakeFiles) Delete(_ context.Context, key string) error {
	if f.delErr != nil {
		return f.delErr
	}
	delete(f.objects, key)
	delete(f.contentTypes, key)
	return nil
}

func (f *fakeFiles) URL(key string) string { return "http://files.test/" + key }

// ---- помощники ----

// Файлы с «магическими» первыми байтами нужных форматов: по ним сервер определяет тип.
func jpegBytes(size int) []byte {
	b := make([]byte, size)
	copy(b, "\xff\xd8\xff\xe0\x00\x10JFIF")
	return b
}

func pngBytes(size int) []byte {
	b := make([]byte, size)
	copy(b, "\x89PNG\r\n\x1a\n")
	return b
}

func webpBytes(size int) []byte {
	b := make([]byte, size)
	copy(b, "RIFF\x00\x00\x00\x00WEBPVP8 ")
	return b
}

// upload отправляет файл как multipart-форму. Content-Type части всегда octet-stream:
// сервер не должен на него полагаться.
func (e *productEnv) upload(path, token, field, filename string, content []byte) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile(field, filename)
	_, _ = part.Write(content)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// productWithOwner создаёт пользователя и его товар №1.
func (e *productEnv) productWithOwner(t *testing.T) string {
	t.Helper()
	token := e.newUser(t, "owner@example.com")
	e.createProduct(t, token, validProduct())
	return token
}

func (e *productEnv) uploadOK(t *testing.T, token string, productID string, content []byte) imageResponse {
	t.Helper()
	rec := e.upload("/api/products/"+productID+"/images", token, "file", "photo.jpg", content)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, want 201; body: %s", rec.Code, rec.Body)
	}
	return decodeBody[imageResponse](t, rec)
}

// ---- тесты ----

func TestUploadImageSuccess(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	content := jpegBytes(1000)

	rec := e.upload("/api/products/1/images", token, "file", "my photo.jpg", content)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body: %s", rec.Code, rec.Body)
	}
	img := decodeBody[imageResponse](t, rec)
	if !strings.HasPrefix(img.URL, "http://files.test/products/1/") || !strings.HasSuffix(img.URL, ".jpg") {
		t.Errorf("unexpected url %q", img.URL)
	}

	if len(e.files.objects) != 1 {
		t.Fatalf("storage has %d files, want 1", len(e.files.objects))
	}
	for key, data := range e.files.objects {
		if !bytes.Equal(data, content) {
			t.Error("stored content differs from uploaded")
		}
		if e.files.contentTypes[key] != "image/jpeg" {
			t.Errorf("stored content type = %q, want image/jpeg", e.files.contentTypes[key])
		}
		if strings.Contains(key, "photo") {
			t.Errorf("client file name must not be part of the key: %q", key)
		}
	}
	if len(e.images.rows) != 1 || e.images.rows[0].SizeBytes != 1000 || e.images.rows[0].ProductID != 1 {
		t.Errorf("unexpected image rows: %+v", e.images.rows)
	}

	// картинка видна в карточке товара и в списке
	p := decodeBody[productResponse](t, e.do(http.MethodGet, "/api/products/1", "", nil))
	if len(p.Images) != 1 || p.Images[0].URL != img.URL {
		t.Errorf("product images = %+v, want the uploaded one", p.Images)
	}
	list := e.list(t, "")
	if len(list.Items) != 1 || len(list.Items[0].Images) != 1 {
		t.Errorf("list must include images: %+v", list.Items)
	}
}

func TestUploadDetectsRealTypeIgnoringFileName(t *testing.T) {
	cases := []struct {
		name       string
		content    []byte
		wantSuffix string
		wantType   string
	}{
		{"png", pngBytes(500), ".png", "image/png"},
		{"webp", webpBytes(500), ".webp", "image/webp"},
		{"jpeg", jpegBytes(500), ".jpg", "image/jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newProductEnv(t)
			token := e.productWithOwner(t)

			rec := e.upload("/api/products/1/images", token, "file", "whatever.bin", tc.content)
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d; body: %s", rec.Code, rec.Body)
			}
			img := decodeBody[imageResponse](t, rec)
			if !strings.HasSuffix(img.URL, tc.wantSuffix) {
				t.Errorf("url %q must end with %s", img.URL, tc.wantSuffix)
			}
			for key := range e.files.objects {
				if e.files.contentTypes[key] != tc.wantType {
					t.Errorf("content type = %q, want %q", e.files.contentTypes[key], tc.wantType)
				}
			}
		})
	}
}

func TestUploadRejectsWrongTypes(t *testing.T) {
	cases := map[string][]byte{
		"text renamed to jpg": []byte("this is not an image at all"),
		"gif":                 append([]byte("GIF89a"), make([]byte, 100)...),
		"svg with script":     []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"windows executable":  append([]byte("MZ"), make([]byte, 100)...),
		"html page":           []byte("<!DOCTYPE html><html><body>hi</body></html>"),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			e := newProductEnv(t)
			token := e.productWithOwner(t)

			rec := e.upload("/api/products/1/images", token, "file", "photo.jpg", content)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("status = %d, want 415; body: %s", rec.Code, rec.Body)
			}
			if len(e.files.objects) != 0 || len(e.images.rows) != 0 {
				t.Error("nothing must be stored for a rejected file")
			}
		})
	}
}

func TestUploadEmptyFile(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	if rec := e.upload("/api/products/1/images", token, "file", "empty.jpg", []byte{}); rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

func TestUploadSizeLimit(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)

	// ровно 5 МБ — можно
	e.uploadOK(t, token, "1", jpegBytes(maxImageBytes))

	// на байт больше и сильно больше — нельзя
	for _, size := range []int{maxImageBytes + 1, 6 << 20} {
		rec := e.upload("/api/products/1/images", token, "file", "big.jpg", jpegBytes(size))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("size %d: status = %d, want 413", size, rec.Code)
		}
	}
	if len(e.files.objects) != 1 || len(e.images.rows) != 1 {
		t.Errorf("only the valid image must be stored: files=%d rows=%d", len(e.files.objects), len(e.images.rows))
	}
}

func TestUploadAuthorization(t *testing.T) {
	e := newProductEnv(t)
	owner := e.newUser(t, "owner@example.com")
	intruder := e.newUser(t, "intruder@example.com")
	e.createProduct(t, owner, validProduct())

	cases := []struct {
		name  string
		path  string
		token string
		want  int
	}{
		{"no token", "/api/products/1/images", "", http.StatusUnauthorized},
		{"garbage token", "/api/products/1/images", "garbage", http.StatusUnauthorized},
		{"foreign product", "/api/products/1/images", intruder, http.StatusForbidden},
		{"product does not exist", "/api/products/999/images", owner, http.StatusNotFound},
		{"bad product id", "/api/products/abc/images", owner, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.upload(tc.path, tc.token, "file", "photo.jpg", jpegBytes(500))
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	if len(e.files.objects) != 0 || len(e.images.rows) != 0 {
		t.Error("nothing must be stored for rejected requests")
	}
}

func TestUploadBadRequests(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)

	if rec := e.upload("/api/products/1/images", token, "wrong_field", "photo.jpg", jpegBytes(500)); rec.Code != http.StatusBadRequest {
		t.Errorf("wrong field name: status = %d, want 400", rec.Code)
	}
	rec := e.do(http.MethodPost, "/api/products/1/images", token, map[string]string{"file": "not a file"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("JSON instead of multipart: status = %d, want 400", rec.Code)
	}
}

func TestUploadImageLimitPerProduct(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)

	for i := 0; i < maxImagesPerProduct; i++ {
		e.uploadOK(t, token, "1", jpegBytes(500))
	}
	rec := e.upload("/api/products/1/images", token, "file", "extra.jpg", jpegBytes(500))
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
	// файл лишней загрузки не должен остаться в хранилище
	if len(e.files.objects) != maxImagesPerProduct || len(e.images.rows) != maxImagesPerProduct {
		t.Errorf("files=%d rows=%d, want %d each", len(e.files.objects), len(e.images.rows), maxImagesPerProduct)
	}
}

func TestUploadRemovesFileWhenDatabaseFails(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	e.images.err = errors.New("connection to secret-host refused")

	rec := e.upload("/api/products/1/images", token, "file", "photo.jpg", jpegBytes(500))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if len(e.files.objects) != 0 {
		t.Errorf("uploaded file must be removed after a database failure, storage has %d files", len(e.files.objects))
	}
	if strings.Contains(rec.Body.String(), "secret-host") {
		t.Errorf("internal error details leaked: %s", rec.Body)
	}
}

func TestUploadStorageFailure(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	e.files.putErr = errors.New("minio is down")

	rec := e.upload("/api/products/1/images", token, "file", "photo.jpg", jpegBytes(500))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if len(e.images.rows) != 0 {
		t.Error("no database record must be created when the upload failed")
	}
	if strings.Contains(rec.Body.String(), "minio") {
		t.Errorf("internal error details leaked: %s", rec.Body)
	}
}

func TestListAttachesImagesToTheRightProducts(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "owner@example.com")
	e.createProduct(t, token, validProduct()) // товар 1
	e.createProduct(t, token, validProduct()) // товар 2
	e.uploadOK(t, token, "2", pngBytes(500))

	list := e.list(t, "")
	if len(list.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(list.Items))
	}
	// сначала новые: товар 2, потом товар 1
	if list.Items[0].ID != 2 || len(list.Items[0].Images) != 1 {
		t.Errorf("product 2 must have its image: %+v", list.Items[0])
	}
	if list.Items[1].ID != 1 || len(list.Items[1].Images) != 0 {
		t.Errorf("product 1 must have no images: %+v", list.Items[1])
	}
}
