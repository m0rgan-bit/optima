package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/m0rgan-bit/optima/internal/db"
)

// Заглушки двух новых методов хранилища картинок.
func (f *fakeImages) DeleteProductImage(_ context.Context, a db.DeleteProductImageParams) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	for i, r := range f.rows {
		if r.ID == a.ID && r.ProductID == a.ProductID {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return r.ObjectKey, nil
		}
	}
	return "", pgx.ErrNoRows
}

func (f *fakeImages) ListProductImageKeys(_ context.Context, productID int64) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	var keys []string
	for _, r := range f.rows {
		if r.ProductID == productID {
			keys = append(keys, r.ObjectKey)
		}
	}
	return keys, nil
}

func imagePath(productID, imageID int64) string {
	return fmt.Sprintf("/api/products/%d/images/%d", productID, imageID)
}

func TestDeleteOwnImage(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	first := e.uploadOK(t, token, "1", jpegBytes(500))
	second := e.uploadOK(t, token, "1", pngBytes(500))

	rec := e.do(http.MethodDelete, imagePath(1, first.ID), token, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body: %s", rec.Code, rec.Body)
	}

	// удалён файл и запись, вторая картинка осталась
	if len(e.files.objects) != 1 || len(e.images.rows) != 1 {
		t.Errorf("files=%d rows=%d, want 1 each", len(e.files.objects), len(e.images.rows))
	}
	p := decodeBody[productResponse](t, e.do(http.MethodGet, "/api/products/1", "", nil))
	if len(p.Images) != 1 || p.Images[0].ID != second.ID {
		t.Errorf("product must keep only the second image: %+v", p.Images)
	}
}

func TestDeleteImageForeignProductForbidden(t *testing.T) {
	e := newProductEnv(t)
	owner := e.productWithOwner(t)
	intruder := e.newUser(t, "intruder@example.com")
	img := e.uploadOK(t, owner, "1", jpegBytes(500))

	if rec := e.do(http.MethodDelete, imagePath(1, img.ID), intruder, nil); rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if len(e.files.objects) != 1 || len(e.images.rows) != 1 {
		t.Error("foreign image must not be deleted")
	}
}

func TestDeleteImageErrors(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	e.createProduct(t, token, validProduct())        // товар 2
	img := e.uploadOK(t, token, "2", jpegBytes(500)) // картинка принадлежит товару 2

	cases := []struct {
		name  string
		path  string
		token string
		want  int
	}{
		{"no token", imagePath(2, img.ID), "", http.StatusUnauthorized},
		{"garbage token", imagePath(2, img.ID), "garbage", http.StatusUnauthorized},
		{"product not found", imagePath(999, img.ID), token, http.StatusNotFound},
		{"image not found", imagePath(2, 999), token, http.StatusNotFound},
		{"image of another product", imagePath(1, img.ID), token, http.StatusNotFound},
		{"bad product id", "/api/products/abc/images/1", token, http.StatusBadRequest},
		{"bad image id", "/api/products/2/images/abc", token, http.StatusBadRequest},
		{"zero image id", "/api/products/2/images/0", token, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := e.do(http.MethodDelete, tc.path, tc.token, nil); rec.Code != tc.want {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	if len(e.files.objects) != 1 || len(e.images.rows) != 1 {
		t.Error("the image must still exist after all failed deletes")
	}
}

func TestDeleteImageSucceedsEvenIfFileRemovalFails(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	img := e.uploadOK(t, token, "1", jpegBytes(500))
	e.files.delErr = errors.New("minio is down")

	if rec := e.do(http.MethodDelete, imagePath(1, img.ID), token, nil); rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204 (the record is gone, the failure is only logged)", rec.Code)
	}
	if len(e.images.rows) != 0 {
		t.Error("database record must be deleted")
	}
}

func TestDeleteProductRemovesItsFilesFromStorage(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)            // товар 1
	e.createProduct(t, token, validProduct()) // товар 2
	for i := 0; i < 3; i++ {
		e.uploadOK(t, token, "1", jpegBytes(500))
	}
	e.uploadOK(t, token, "2", pngBytes(500))

	if rec := e.do(http.MethodDelete, "/api/products/1", token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}

	// все три файла товара 1 удалены, файл товара 2 остался
	if len(e.files.objects) != 1 {
		t.Fatalf("storage has %d files, want 1 (only product 2's)", len(e.files.objects))
	}
	for key := range e.files.objects {
		if !strings.HasPrefix(key, "products/2/") {
			t.Errorf("unexpected file left in storage: %s", key)
		}
	}
}

func TestDeleteForeignProductKeepsItsFiles(t *testing.T) {
	e := newProductEnv(t)
	owner := e.productWithOwner(t)
	intruder := e.newUser(t, "intruder@example.com")
	e.uploadOK(t, owner, "1", jpegBytes(500))
	e.uploadOK(t, owner, "1", jpegBytes(500))

	if rec := e.do(http.MethodDelete, "/api/products/1", intruder, nil); rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if len(e.files.objects) != 2 {
		t.Errorf("files of a foreign product must stay in storage, have %d", len(e.files.objects))
	}
}

func TestDeleteProductWithoutImagesStillWorks(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	if rec := e.do(http.MethodDelete, "/api/products/1", token, nil); rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", rec.Code)
	}
}

func TestDeleteProductFailsCleanlyWhenImageKeysCannotBeRead(t *testing.T) {
	e := newProductEnv(t)
	token := e.productWithOwner(t)
	e.uploadOK(t, token, "1", jpegBytes(500))
	e.images.err = errors.New("db down")

	if rec := e.do(http.MethodDelete, "/api/products/1", token, nil); rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if len(e.products.items) != 1 {
		t.Error("the product must not be deleted if its files cannot be listed (otherwise they would be orphaned)")
	}
}
