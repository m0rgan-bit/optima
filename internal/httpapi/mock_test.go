package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/mock"

	"github.com/m0rgan-bit/optima/internal/auth"
	"github.com/m0rgan-bit/optima/internal/db"
	"github.com/m0rgan-bit/optima/internal/httpapi/mocks"
)

// Тесты на сгенерированных моках проверяют ВЗАИМОДЕЙСТВИЯ: какие методы хранилищ вызваны,
// с какими аргументами, сколько раз и в каком порядке. Мок строгий: вызов, который
// не был заранее описан, роняет тест. А если ожидаемый вызов не произошёл, тест падает при завершении.

type mockedApp struct {
	e        *productEnv // только для отправки запросов (e.do, e.upload)
	pinger   *mocks.MockPinger
	products *mocks.MockProductStore
	images   *mocks.MockImageStore
	files    *mocks.MockFileStorage
	token    string // настоящий токен пользователя с id 1
}

func newMockedApp(t *testing.T) *mockedApp {
	t.Helper()
	tm, err := auth.NewTokenManager("test-secret-that-is-at-least-32-characters-long", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	token, err := tm.Issue(1)
	if err != nil {
		t.Fatal(err)
	}

	app := &mockedApp{
		pinger:   mocks.NewMockPinger(t),
		products: mocks.NewMockProductStore(t),
		images:   mocks.NewMockImageStore(t),
		files:    mocks.NewMockFileStorage(t),
		token:    token,
	}
	handler := NewRouter(Deps{
		DB:         app.pinger,
		Categories: mocks.NewMockCategoryLister(t), // без ожиданий: любой вызов — ошибка
		Users:      mocks.NewMockUserStore(t),
		Products:   app.products,
		Images:     app.images,
		Files:      app.files,
		Tokens:     tm,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	app.e = &productEnv{testEnv: &testEnv{h: handler}}
	return app
}

func TestMocks_UploadRemovesExactlyTheFileItStored(t *testing.T) {
	app := newMockedApp(t)
	app.products.EXPECT().GetProduct(mock.Anything, int64(7)).
		Return(db.GetProductRow{ID: 7, SellerID: 1}, nil)

	var storedKey string
	app.files.EXPECT().
		Put(mock.Anything,
			mock.MatchedBy(func(key string) bool {
				return strings.HasPrefix(key, "products/7/") && strings.HasSuffix(key, ".png")
			}),
			mock.Anything, int64(500), "image/png").
		Run(func(_ context.Context, key string, _ io.Reader, _ int64, _ string) { storedKey = key }).
		Return(nil)

	app.images.EXPECT().CreateProductImage(mock.Anything, mock.Anything).
		Return(db.ProductImage{}, errors.New("db down"))

	// запись в базу не удалась: должен быть удалён именно тот файл, который только что загрузили, и ровно один раз
	app.files.EXPECT().
		Delete(mock.Anything, mock.MatchedBy(func(key string) bool { return key != "" && key == storedKey })).
		Return(nil).Once()

	rec := app.e.upload("/api/products/7/images", app.token, "file", "photo.png", pngBytes(500))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500; body: %s", rec.Code, rec.Body)
	}
}

func TestMocks_DeleteProductListsKeysFirstThenRemovesEachFileOnce(t *testing.T) {
	app := newMockedApp(t)

	listKeys := app.images.EXPECT().ListProductImageKeys(mock.Anything, int64(5)).
		Return([]string{"products/5/a.jpg", "products/5/b.png"}, nil)

	// удаление товара допустимо только ПОСЛЕ чтения ключей: иначе файлы нельзя было бы найти и удалить
	deleteProduct := app.products.EXPECT().
		DeleteProduct(mock.Anything, db.DeleteProductParams{ID: 5, SellerID: 1}).
		Return(int64(1), nil)
	deleteProduct.NotBefore(listKeys.Call)

	// а файлы удаляются только после успешного удаления товара, по одному разу
	app.files.EXPECT().Delete(mock.Anything, "products/5/a.jpg").Return(nil).Once().NotBefore(deleteProduct.Call)
	app.files.EXPECT().Delete(mock.Anything, "products/5/b.png").Return(nil).Once().NotBefore(deleteProduct.Call)

	if rec := app.e.do(http.MethodDelete, "/api/products/5", app.token, nil); rec.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204; body: %s", rec.Code, rec.Body)
	}
}

func TestMocks_DeletingForeignProductNeverTouchesStorage(t *testing.T) {
	app := newMockedApp(t)
	app.images.EXPECT().ListProductImageKeys(mock.Anything, int64(5)).Return([]string{"products/5/a.jpg"}, nil)
	app.products.EXPECT().DeleteProduct(mock.Anything, db.DeleteProductParams{ID: 5, SellerID: 1}).Return(int64(0), nil)
	app.products.EXPECT().GetProduct(mock.Anything, int64(5)).Return(db.GetProductRow{ID: 5, SellerID: 2}, nil)
	// у app.files нет ожиданий: любая попытка удалить чужой файл уронит тест

	if rec := app.e.do(http.MethodDelete, "/api/products/5", app.token, nil); rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403; body: %s", rec.Code, rec.Body)
	}
}

func TestMocks_InvalidInputNeverReachesStorage(t *testing.T) {
	app := newMockedApp(t) // ни у одного мока нет ожиданий: любой вызов роняет тест

	cases := []struct {
		name string
		do   func() int
		want int
	}{
		{"negative price", func() int {
			return app.e.do(http.MethodPost, "/api/products", app.token,
				map[string]any{"title": "x", "price": -1, "category_id": 1}).Code
		}, http.StatusBadRequest},
		{"upload without token", func() int {
			return app.e.upload("/api/products/1/images", "", "file", "p.png", pngBytes(100)).Code
		}, http.StatusUnauthorized},
		{"create without token", func() int {
			return app.e.do(http.MethodPost, "/api/products", "", validProduct()).Code
		}, http.StatusUnauthorized},
		{"bad product id", func() int {
			return app.e.do(http.MethodDelete, "/api/products/abc", app.token, nil).Code
		}, http.StatusBadRequest},
		{"invalid search text", func() int {
			return app.e.do(http.MethodGet, "/api/products?q=%EF%EB%E0", "", nil).Code
		}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.do(); got != tc.want {
				t.Errorf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestMocks_MissingProductDoesNotLoadImages(t *testing.T) {
	app := newMockedApp(t)
	app.products.EXPECT().GetProduct(mock.Anything, int64(9)).Return(db.GetProductRow{}, pgx.ErrNoRows)
	// у app.images нет ожиданий: для несуществующего товара картинки читать не должны

	if rec := app.e.do(http.MethodGet, "/api/products/9", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestMocks_HealthReportsDatabaseFailureWithoutDetails(t *testing.T) {
	app := newMockedApp(t)
	app.pinger.EXPECT().Ping(mock.Anything).Return(errors.New("connection to secret-host refused"))

	rec := app.e.do(http.MethodGet, "/health", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-host") {
		t.Errorf("internal details leaked: %s", rec.Body)
	}
}
