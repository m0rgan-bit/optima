package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m0rgan-bit/optima/internal/auth"
	"github.com/m0rgan-bit/optima/internal/db"
)

// ---- заглушка хранилища товаров ----

type fakeProducts struct {
	categories map[int64]string
	items      []db.GetProductRow // в порядке создания
	next       int64
	clock      time.Time
	err        error // если задана, любой метод вернёт эту ошибку
}

func newFakeProducts() *fakeProducts {
	return &fakeProducts{
		categories: map[int64]string{1: "Электроника", 2: "Одежда и обувь"},
		next:       1,
		clock:      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

func categoryFKError() error {
	return &pgconn.PgError{Code: foreignKeyViolation, ConstraintName: "products_category_id_fkey"}
}

func (f *fakeProducts) CreateProduct(_ context.Context, a db.CreateProductParams) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	name, ok := f.categories[a.CategoryID]
	if !ok {
		return 0, categoryFKError()
	}
	f.clock = f.clock.Add(time.Second) // у каждого нового товара время больше, чем у предыдущего
	p := db.GetProductRow{
		ID: f.next, SellerID: a.SellerID, CategoryID: a.CategoryID, CategoryName: name,
		Title: a.Title, Description: a.Description, Price: a.Price,
		CreatedAt: f.clock, UpdatedAt: f.clock,
	}
	f.items = append(f.items, p)
	f.next++
	return p.ID, nil
}

func (f *fakeProducts) GetProduct(_ context.Context, id int64) (db.GetProductRow, error) {
	if f.err != nil {
		return db.GetProductRow{}, f.err
	}
	for _, p := range f.items {
		if p.ID == id {
			return p, nil
		}
	}
	return db.GetProductRow{}, pgx.ErrNoRows
}

// UpdateProduct меняет товар только если совпали id И продавец — как наш SQL-запрос.
func (f *fakeProducts) UpdateProduct(_ context.Context, a db.UpdateProductParams) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	for i := range f.items {
		p := &f.items[i]
		if p.ID != a.ID || p.SellerID != a.SellerID {
			continue
		}
		name, ok := f.categories[a.CategoryID]
		if !ok {
			return 0, categoryFKError()
		}
		p.CategoryID, p.CategoryName = a.CategoryID, name
		p.Title, p.Description, p.Price = a.Title, a.Description, a.Price
		return 1, nil
	}
	return 0, nil
}

func (f *fakeProducts) DeleteProduct(_ context.Context, a db.DeleteProductParams) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	for i, p := range f.items {
		if p.ID == a.ID && p.SellerID == a.SellerID {
			f.items = append(f.items[:i], f.items[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

// ---- окружение и помощники ----

type productEnv struct {
	*testEnv
	products *fakeProducts
	images   *fakeImages
	files    *fakeFiles
}

func newProductEnv(t *testing.T) *productEnv {
	t.Helper()
	tm, err := auth.NewTokenManager("test-secret-that-is-at-least-32-characters-long", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	users := newFakeUsers()
	products := newFakeProducts()
	images, files := &fakeImages{}, newFakeFiles()
	h := NewRouter(Deps{
		DB:         okPinger{},
		Categories: noCategories{},
		Users:      users,
		Products:   products,
		Images:     images,
		Files:      files,
		Tokens:     tm,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return &productEnv{testEnv: &testEnv{h: h, users: users, tokens: tm}, products: products, images: images, files: files}
}

// newUser регистрирует пользователя и возвращает его токен.
func (e *productEnv) newUser(t *testing.T, email string) string {
	t.Helper()
	if rec := e.register(email, "password123"); rec.Code != http.StatusCreated {
		t.Fatalf("register status = %d; body: %s", rec.Code, rec.Body)
	}
	return e.mustLogin(t, email, "password123")
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("bad JSON %q: %v", rec.Body.String(), err)
	}
	return v
}

func validProduct() map[string]any {
	return map[string]any{"title": "Red dress", "description": "New, size M", "price": 349900, "category_id": 2}
}

func updateBody() map[string]any {
	return map[string]any{"title": "Red dress (sale)", "description": "New", "price": 299900, "category_id": 2}
}

func (e *productEnv) createProduct(t *testing.T, token string, body any) productResponse {
	t.Helper()
	rec := e.do(http.MethodPost, "/api/products", token, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body)
	}
	return decodeBody[productResponse](t, rec)
}

// ---- создание ----

func TestCreateProductRequiresAuth(t *testing.T) {
	e := newProductEnv(t)

	for name, token := range map[string]string{"no token": "", "garbage token": "garbage"} {
		rec := e.do(http.MethodPost, "/api/products", token, validProduct())
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rec.Code)
		}
	}
	if len(e.products.items) != 0 {
		t.Error("product must not be created without authorization")
	}
}

func TestCreateProductSuccess(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")

	rec := e.do(http.MethodPost, "/api/products", token, validProduct())
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body: %s", rec.Code, rec.Body)
	}
	if loc := rec.Header().Get("Location"); loc != "/api/products/1" {
		t.Errorf("Location = %q, want /api/products/1", loc)
	}
	p := decodeBody[productResponse](t, rec)
	if p.Seller.ID != 1 {
		t.Errorf("seller id = %d, want 1 (owner of the token)", p.Seller.ID)
	}
	if p.Category.ID != 2 || p.Category.Name != "Одежда и обувь" {
		t.Errorf("category = %+v", p.Category)
	}
	if p.Price != 349900 || p.Title != "Red dress" {
		t.Errorf("unexpected product: %+v", p)
	}
	if !strings.Contains(rec.Body.String(), `"images":[]`) {
		t.Errorf("images must be an empty list, body: %s", rec.Body)
	}
}

func TestCreateProductClientCannotChooseSeller(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")

	body := validProduct()
	body["seller_id"] = 999 // попытка создать товар «от имени» другого человека
	rec := e.do(http.MethodPost, "/api/products", token, body)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
	if len(e.products.items) != 0 {
		t.Error("product must not be created")
	}
}

func TestCreateProductValidation(t *testing.T) {
	cases := []struct {
		name string
		body any
	}{
		{"empty title", map[string]any{"title": "", "price": 100, "category_id": 1}},
		{"blank title", map[string]any{"title": "   ", "price": 100, "category_id": 1}},
		{"title too long", map[string]any{"title": strings.Repeat("a", 201), "price": 100, "category_id": 1}},
		{"description too long", map[string]any{"title": "x", "description": strings.Repeat("a", maxDescriptionRunes+1), "price": 100, "category_id": 1}},
		{"negative price", map[string]any{"title": "x", "price": -1, "category_id": 1}},
		{"price too large", map[string]any{"title": "x", "price": int64(maxPriceKopecks + 1), "category_id": 1}},
		{"fractional price", `{"title":"x","price":12.5,"category_id":1}`},
		{"price as string", `{"title":"x","price":"100","category_id":1}`},
		{"missing category", map[string]any{"title": "x", "price": 100}},
		{"unknown category", map[string]any{"title": "x", "price": 100, "category_id": 999}},
		{"not json", "oops"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newProductEnv(t)
			token := e.newUser(t, "seller@example.com")

			rec := e.do(http.MethodPost, "/api/products", token, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body)
			}
			if len(e.products.items) != 0 {
				t.Error("product must not be created on invalid input")
			}
		})
	}
}

func TestCreateProductUnknownCategoryMessage(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")

	rec := e.do(http.MethodPost, "/api/products", token, map[string]any{"title": "x", "price": 100, "category_id": 999})
	if !strings.Contains(rec.Body.String(), "category does not exist") {
		t.Errorf("body = %s, want a clear message about the category", rec.Body)
	}
}

// ---- просмотр ----

func TestGetProductIsPublic(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.createProduct(t, token, validProduct())

	rec := e.do(http.MethodGet, "/api/products/1", "", nil) // без токена
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if p := decodeBody[productResponse](t, rec); p.Title != "Red dress" {
		t.Errorf("title = %q", p.Title)
	}
}

func TestGetProductErrors(t *testing.T) {
	e := newProductEnv(t)
	cases := map[string]int{
		"/api/products/999": http.StatusNotFound,
		"/api/products/abc": http.StatusBadRequest,
		"/api/products/0":   http.StatusBadRequest,
		"/api/products/-5":  http.StatusBadRequest,
	}
	for path, want := range cases {
		if rec := e.do(http.MethodGet, path, "", nil); rec.Code != want {
			t.Errorf("GET %s: status = %d, want %d", path, rec.Code, want)
		}
	}
}

// ---- редактирование ----

func TestUpdateOwnProduct(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.createProduct(t, token, validProduct())

	rec := e.do(http.MethodPut, "/api/products/1", token, updateBody())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	p := decodeBody[productResponse](t, e.do(http.MethodGet, "/api/products/1", "", nil))
	if p.Title != "Red dress (sale)" || p.Price != 299900 {
		t.Errorf("product was not updated: %+v", p)
	}
}

func TestUpdateForeignProductForbidden(t *testing.T) {
	e := newProductEnv(t)
	owner := e.newUser(t, "owner@example.com")
	intruder := e.newUser(t, "intruder@example.com")
	e.createProduct(t, owner, validProduct())

	rec := e.do(http.MethodPut, "/api/products/1", intruder, map[string]any{
		"title": "HACKED", "description": "", "price": 1, "category_id": 1,
	})
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if got := e.products.items[0]; got.Title != "Red dress" || got.Price != 349900 {
		t.Errorf("foreign product was modified: %+v", got)
	}
}

func TestUpdateErrors(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.createProduct(t, token, validProduct())

	cases := []struct {
		name  string
		path  string
		token string
		body  any
		want  int
	}{
		{"no token", "/api/products/1", "", updateBody(), http.StatusUnauthorized},
		{"not found", "/api/products/999", token, updateBody(), http.StatusNotFound},
		{"bad id", "/api/products/abc", token, updateBody(), http.StatusBadRequest},
		{"empty title", "/api/products/1", token, map[string]any{"title": "", "price": 1, "category_id": 1}, http.StatusBadRequest},
		{"unknown category", "/api/products/1", token, map[string]any{"title": "x", "price": 1, "category_id": 999}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := e.do(http.MethodPut, tc.path, tc.token, tc.body); rec.Code != tc.want {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	if got := e.products.items[0]; got.Title != "Red dress" {
		t.Errorf("product must stay unchanged after failed updates: %+v", got)
	}
}

// ---- удаление ----

func TestDeleteOwnProduct(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.createProduct(t, token, validProduct())

	if rec := e.do(http.MethodDelete, "/api/products/1", token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if rec := e.do(http.MethodGet, "/api/products/1", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted product: status = %d, want 404", rec.Code)
	}
}

func TestDeleteForeignProductForbidden(t *testing.T) {
	e := newProductEnv(t)
	owner := e.newUser(t, "owner@example.com")
	intruder := e.newUser(t, "intruder@example.com")
	e.createProduct(t, owner, validProduct())

	if rec := e.do(http.MethodDelete, "/api/products/1", intruder, nil); rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if len(e.products.items) != 1 {
		t.Error("foreign product must not be deleted")
	}
}

func TestDeleteErrors(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.createProduct(t, token, validProduct())

	cases := []struct {
		name  string
		path  string
		token string
		want  int
	}{
		{"no token", "/api/products/1", "", http.StatusUnauthorized},
		{"not found", "/api/products/999", token, http.StatusNotFound},
		{"bad id", "/api/products/abc", token, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := e.do(http.MethodDelete, tc.path, tc.token, nil); rec.Code != tc.want {
				t.Errorf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
	if len(e.products.items) != 1 {
		t.Error("product must still exist after failed deletes")
	}
}

// ---- список и пагинация ----

func TestListPagination(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	for i := 1; i <= 25; i++ {
		e.createProduct(t, token, map[string]any{"title": fmt.Sprintf("Product %d", i), "price": 100, "category_id": 1})
	}

	get := func(query string) productListResponse {
		t.Helper()
		rec := e.do(http.MethodGet, "/api/products"+query, "", nil) // без токена: каталог публичный
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/products%s: status = %d; body: %s", query, rec.Code, rec.Body)
		}
		return decodeBody[productListResponse](t, rec)
	}

	p1 := get("?per_page=10")
	if len(p1.Items) != 10 || p1.Page != 1 || p1.PerPage != 10 || p1.Total != 25 || p1.TotalPages != 3 {
		t.Errorf("page 1: %d items, page=%d per_page=%d total=%d pages=%d", len(p1.Items), p1.Page, p1.PerPage, p1.Total, p1.TotalPages)
	}
	if p1.Items[0].Title != "Product 25" || p1.Items[9].Title != "Product 16" {
		t.Errorf("page 1 must start with the newest products: first=%q last=%q", p1.Items[0].Title, p1.Items[9].Title)
	}

	p3 := get("?page=3&per_page=10")
	if len(p3.Items) != 5 || p3.Items[4].Title != "Product 1" {
		t.Errorf("page 3: %d items, last=%q; want 5 items ending with Product 1", len(p3.Items), p3.Items[len(p3.Items)-1].Title)
	}

	// страницы не пересекаются и ничего не теряют
	seen := map[int64]bool{}
	for page := 1; page <= 3; page++ {
		for _, it := range get(fmt.Sprintf("?page=%d&per_page=10", page)).Items {
			if seen[it.ID] {
				t.Errorf("product %d appears on two pages", it.ID)
			}
			seen[it.ID] = true
		}
	}
	if len(seen) != 25 {
		t.Errorf("pages cover %d products, want 25", len(seen))
	}

	// по умолчанию 20 на странице
	if d := get(""); d.PerPage != 20 || len(d.Items) != 20 {
		t.Errorf("default page: per_page=%d, items=%d; want 20 and 20", d.PerPage, len(d.Items))
	}

	// страница за пределами — не ошибка, а пустой список
	rec := e.do(http.MethodGet, "/api/products?page=4&per_page=10", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("page beyond the end: status = %d, body = %s", rec.Code, rec.Body)
	}
}

func TestListEmptyCatalog(t *testing.T) {
	e := newProductEnv(t)
	rec := e.do(http.MethodGet, "/api/products", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	list := decodeBody[productListResponse](t, rec)
	if list.Total != 0 || list.TotalPages != 0 || !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("empty catalog: %+v, body: %s", list, rec.Body)
	}
}

func TestListInvalidPagination(t *testing.T) {
	e := newProductEnv(t)
	for _, q := range []string{
		"?page=0", "?page=-1", "?page=abc", "?page=1000001",
		"?per_page=0", "?per_page=101", "?per_page=abc", "?per_page=-5",
	} {
		if rec := e.do(http.MethodGet, "/api/products"+q, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/products%s: status = %d, want 400", q, rec.Code)
		}
	}
}

// ---- сбои хранилища ----

func TestProductStoreErrorsHideDetails(t *testing.T) {
	e := newProductEnv(t)
	e.products.err = errors.New("connection to secret-host:5432 refused")

	for _, path := range []string{"/api/products", "/api/products/1"} {
		rec := e.do(http.MethodGet, path, "", nil)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("GET %s: status = %d, want 500", path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret-host") {
			t.Errorf("GET %s: internal error details leaked: %s", path, rec.Body)
		}
	}
}

// ilikeContains повторяет для заглушки поведение «title ILIKE '%текст%'»:
// без учёта регистра, с расшифровкой экранированных \% \_ \\ .
func ilikeContains(title, pattern string) bool {
	inner := strings.TrimSuffix(strings.TrimPrefix(pattern, "%"), "%")
	inner = strings.NewReplacer(`\\`, `\`, `\%`, `%`, `\_`, `_`).Replace(inner)
	return strings.Contains(strings.ToLower(title), strings.ToLower(inner))
}

// filtered возвращает подходящие товары, сначала новые — как наш SQL.
func (f *fakeProducts) filtered(titlePattern *string, categoryID, minPrice, maxPrice *int64) []db.GetProductRow {
	var out []db.GetProductRow
	for i := len(f.items) - 1; i >= 0; i-- {
		p := f.items[i]
		if titlePattern != nil && !ilikeContains(p.Title, *titlePattern) {
			continue
		}
		if categoryID != nil && p.CategoryID != *categoryID {
			continue
		}
		if minPrice != nil && p.Price < *minPrice {
			continue
		}
		if maxPrice != nil && p.Price > *maxPrice {
			continue
		}
		out = append(out, p)
	}
	return out
}

func (f *fakeProducts) ListProducts(_ context.Context, a db.ListProductsParams) ([]db.ListProductsRow, error) {
	if f.err != nil {
		return nil, f.err
	}
	all := f.filtered(a.TitlePattern, a.CategoryID, a.MinPrice, a.MaxPrice)
	start := min(int(a.PageOffset), len(all))
	end := min(start+int(a.PageLimit), len(all))
	rows := make([]db.ListProductsRow, 0, end-start)
	for _, p := range all[start:end] {
		rows = append(rows, db.ListProductsRow(p))
	}
	return rows, nil
}

func (f *fakeProducts) CountProducts(_ context.Context, a db.CountProductsParams) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	return int64(len(f.filtered(a.TitlePattern, a.CategoryID, a.MinPrice, a.MaxPrice))), nil
}
