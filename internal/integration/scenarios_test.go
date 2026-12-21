//go:build integration

package integration

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func assertTitles(t *testing.T, label string, l productList, want ...string) {
	t.Helper()
	got := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		got = append(got, it.Title)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %q, want %q", label, got, want)
	}
	if l.Total != int64(len(want)) {
		t.Errorf("%s: total = %d, want %d", label, l.Total, len(want))
	}
}

func TestHealthWithRealDatabase(t *testing.T) {
	e := newEnv(t)
	e.do(http.MethodGet, "/health", "", nil).want(http.StatusOK)
}

func TestAuthFlow(t *testing.T) {
	e := newEnv(t)
	creds := func(email, password string) map[string]string {
		return map[string]string{"email": email, "password": password}
	}

	e.do(http.MethodPost, "/api/auth/register", "", creds("Alice@Example.com", testPassword)).want(http.StatusCreated)

	// настоящий уникальный индекс по lower(email): тот же адрес в другом регистре занят
	e.do(http.MethodPost, "/api/auth/register", "", creds("ALICE@example.com", "another-password")).want(http.StatusConflict)

	var login struct {
		AccessToken string `json:"access_token"`
	}
	e.do(http.MethodPost, "/api/auth/login", "", creds("alice@EXAMPLE.com", testPassword)).want(http.StatusOK).decode(&login)

	var me struct {
		Email string `json:"email"`
	}
	e.do(http.MethodGet, "/api/auth/me", login.AccessToken, nil).want(http.StatusOK).decode(&me)
	if me.Email != "alice@example.com" {
		t.Errorf("email = %q, want lower-cased alice@example.com", me.Email)
	}

	wrongPass := e.do(http.MethodPost, "/api/auth/login", "", creds("alice@example.com", "wrong-password")).want(http.StatusUnauthorized)
	unknown := e.do(http.MethodPost, "/api/auth/login", "", creds("nobody@example.com", testPassword)).want(http.StatusUnauthorized)
	if !bytes.Equal(wrongPass.Body, unknown.Body) {
		t.Errorf("responses differ, this lets attackers find registered emails:\n%s\n%s", wrongPass.Body, unknown.Body)
	}

	e.do(http.MethodGet, "/api/auth/me", "", nil).want(http.StatusUnauthorized)
	e.do(http.MethodGet, "/api/auth/me", "garbage", nil).want(http.StatusUnauthorized)

	// в базе лежит хеш, а не пароль
	hash := e.queryString("SELECT password_hash FROM users WHERE lower(email) = 'alice@example.com'")
	if hash == testPassword || !strings.HasPrefix(hash, "$2") {
		t.Errorf("stored value %q is not a bcrypt hash", hash)
	}
}

func TestProductOwnershipAndCategories(t *testing.T) {
	e := newEnv(t)
	owner := e.newUser("owner@example.com")
	intruder := e.newUser("intruder@example.com")

	p := e.createProduct(owner, "Red dress", 349900, 2)
	if p.Category.Name != "Одежда и обувь" { // настоящий JOIN с категорией из миграции
		t.Errorf("category = %+v", p.Category)
	}
	if p.Seller.ID == 0 {
		t.Error("seller id must be set")
	}

	path := fmt.Sprintf("/api/products/%d", p.ID)
	var got product

	update := map[string]any{"title": "Red dress (sale)", "description": "", "price": 299900, "category_id": 2}
	e.do(http.MethodPut, path, owner, update).want(http.StatusOK).decode(&got)
	if got.Title != "Red dress (sale)" || got.Price != 299900 {
		t.Errorf("not updated: %+v", got)
	}

	// чужой не может ни изменить, ни удалить
	hack := map[string]any{"title": "HACKED", "description": "", "price": 1, "category_id": 1}
	e.do(http.MethodPut, path, intruder, hack).want(http.StatusForbidden)
	e.do(http.MethodDelete, path, intruder, nil).want(http.StatusForbidden)
	e.do(http.MethodGet, path, "", nil).want(http.StatusOK).decode(&got)
	if got.Title != "Red dress (sale)" || got.Price != 299900 {
		t.Errorf("foreign product was modified: %+v", got)
	}

	// несуществующая категория: настоящее нарушение внешнего ключа превращается в понятный 400
	r := e.do(http.MethodPost, "/api/products", owner, map[string]any{"title": "x", "price": 1, "category_id": 999}).want(http.StatusBadRequest)
	if !strings.Contains(string(r.Body), "category does not exist") {
		t.Errorf("body = %s", r.Body)
	}

	e.do(http.MethodDelete, path, owner, nil).want(http.StatusNoContent)
	e.do(http.MethodGet, path, "", nil).want(http.StatusNotFound)
}

func TestSearchAndFiltersOnRealDatabase(t *testing.T) {
	e := newEnv(t)
	token := e.newUser("seller@example.com")

	// порядок создания важен: в списке сначала идут новые
	seed := []struct {
		title    string
		price    int64
		category int64
	}{
		{"Красное ПЛАТЬЕ", 349900, 2},
		{"Вечернее платье", 599900, 2},
		{"Кроссовки Nike", 899900, 2},
		{"Ноутбук Lenovo", 5499900, 1},
		{"Скидка 50% на куртки", 199900, 2},
		{"a_b", 100, 3},
		{"axb", 100, 3},
	}
	for _, s := range seed {
		e.createProduct(token, s.title, s.price, s.category)
	}

	q := func(kv ...string) url.Values {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}

	// регистр и часть слова, в том числе для кириллицы
	assertTitles(t, "платье", e.search(q("q", "платье")), "Красное ПЛАТЬЕ", "Вечернее платье")
	assertTitles(t, "ПЛАТЬЕ", e.search(q("q", "ПЛАТЬЕ")), "Красное ПЛАТЬЕ", "Вечернее платье")
	assertTitles(t, "латье", e.search(q("q", "латье")), "Красное ПЛАТЬЕ", "Вечернее платье")
	assertTitles(t, "nike", e.search(q("q", "nike")), "Кроссовки Nike")
	assertTitles(t, "no match", e.search(q("q", "несуществующее")))

	// служебные символы LIKE ищутся как обычный текст
	assertTitles(t, "%", e.search(q("q", "%")), "Скидка 50% на куртки")
	assertTitles(t, "_", e.search(q("q", "_")), "a_b")

	// фильтры
	assertTitles(t, "category 1", e.search(q("category_id", "1")), "Ноутбук Lenovo")
	assertTitles(t, "category 3", e.search(q("category_id", "3")), "a_b", "axb")
	assertTitles(t, "price range", e.search(q("min_price", "500000", "max_price", "900000")), "Вечернее платье", "Кроссовки Nike")
	assertTitles(t, "combined", e.search(q("q", "платье", "category_id", "2", "max_price", "400000")), "Красное ПЛАТЬЕ")

	// пагинация: страницы не пересекаются, порядок от новых к старым
	seen := map[int64]bool{}
	var order []string
	for page := 1; page <= 3; page++ {
		l := e.search(q("per_page", "3", "page", strconv.Itoa(page)))
		if l.Total != 7 || l.TotalPages != 3 {
			t.Errorf("page %d: total=%d pages=%d, want 7 and 3", page, l.Total, l.TotalPages)
		}
		for _, it := range l.Items {
			if seen[it.ID] {
				t.Errorf("product %d appears on two pages", it.ID)
			}
			seen[it.ID] = true
			order = append(order, it.Title)
		}
	}
	if len(seen) != 7 {
		t.Errorf("pages cover %d products, want 7", len(seen))
	}
	if order[0] != "axb" || order[6] != "Красное ПЛАТЬЕ" {
		t.Errorf("order must be newest first, got %q", order)
	}
}

func TestInvalidTextIsRejected(t *testing.T) {
	e := newEnv(t)
	token := e.newUser("seller@example.com")

	e.do(http.MethodPost, "/api/products", token, `{"title":"a\u0000b","price":100,"category_id":1}`).want(http.StatusBadRequest)
	e.do(http.MethodGet, "/api/products?q=a%00b", "", nil).want(http.StatusBadRequest)
	e.do(http.MethodGet, "/api/products?q=%EF%EB%E0", "", nil).want(http.StatusBadRequest)

	if total := e.search(nil).Total; total != 0 {
		t.Errorf("nothing must be stored, total = %d", total)
	}
}

func TestImageLifecycleWithRealMinIO(t *testing.T) {
	e := newEnv(t)
	owner := e.newUser("owner@example.com")
	intruder := e.newUser("intruder@example.com")
	p := e.createProduct(owner, "Dress", 1000, 2)
	prefix := fmt.Sprintf("products/%d/", p.ID)

	var img image
	e.upload(p.ID, owner, "photo.png", tinyPNG).want(http.StatusCreated).decode(&img)

	// файл реально лежит в MinIO
	if keys := e.objectKeys(prefix); len(keys) != 1 {
		t.Fatalf("storage has %d files for the product, want 1: %v", len(keys), keys)
	}
	// и открывается по публичной ссылке без авторизации
	status, body, ctype := httpGet(t, img.URL)
	if status != http.StatusOK || !bytes.Equal(body, tinyPNG) || ctype != "image/png" {
		t.Errorf("GET %s: status=%d type=%q, equal=%v", img.URL, status, ctype, bytes.Equal(body, tinyPNG))
	}
	// а список файлов бакета посторонним недоступен
	status, body, _ = httpGet(t, e.publicURL+"/"+e.bucket+"/")
	if status == http.StatusOK || bytes.Contains(body, []byte("<Key>")) {
		t.Errorf("bucket listing must not be public: status=%d", status)
	}

	// картинка видна в карточке товара
	var card product
	e.do(http.MethodGet, fmt.Sprintf("/api/products/%d", p.ID), "", nil).want(http.StatusOK).decode(&card)
	if len(card.Images) != 1 || card.Images[0].URL != img.URL {
		t.Errorf("card images = %+v", card.Images)
	}

	// текст, переименованный в png, не принимается; чужой не может ни загрузить, ни удалить
	e.upload(p.ID, owner, "fake.png", []byte("this is not an image")).want(http.StatusUnsupportedMediaType)
	e.upload(p.ID, intruder, "photo.png", tinyPNG).want(http.StatusForbidden)
	imgPath := fmt.Sprintf("/api/products/%d/images/%d", p.ID, img.ID)
	e.do(http.MethodDelete, imgPath, intruder, nil).want(http.StatusForbidden)
	if keys := e.objectKeys(prefix); len(keys) != 1 {
		t.Errorf("storage has %d files, want 1 (nothing extra, nothing removed)", len(keys))
	}

	// хозяин удаляет: исчезают и файл, и запись
	e.do(http.MethodDelete, imgPath, owner, nil).want(http.StatusNoContent)
	if keys := e.objectKeys(prefix); len(keys) != 0 {
		t.Errorf("file must be removed from storage, still there: %v", keys)
	}
	if n := e.count("SELECT count(*) FROM product_images WHERE product_id = $1", p.ID); n != 0 {
		t.Errorf("image row must be removed, %d left", n)
	}
	if status, _, _ := httpGet(t, img.URL); status != http.StatusNotFound {
		t.Errorf("deleted image: status = %d, want 404", status)
	}
	e.do(http.MethodDelete, imgPath, owner, nil).want(http.StatusNotFound)
}

func TestDeletingProductRemovesItsFilesAndRows(t *testing.T) {
	e := newEnv(t)
	token := e.newUser("owner@example.com")
	doomed := e.createProduct(token, "Doomed", 1000, 1)
	kept := e.createProduct(token, "Kept", 1000, 1)

	var firstURL string
	for i := 0; i < 3; i++ {
		var img image
		e.upload(doomed.ID, token, "photo.png", tinyPNG).want(http.StatusCreated).decode(&img)
		if i == 0 {
			firstURL = img.URL
		}
	}
	e.upload(kept.ID, token, "photo.png", tinyPNG).want(http.StatusCreated)

	doomedPrefix := fmt.Sprintf("products/%d/", doomed.ID)
	if n := len(e.objectKeys(doomedPrefix)); n != 3 {
		t.Fatalf("storage has %d files, want 3", n)
	}

	e.do(http.MethodDelete, fmt.Sprintf("/api/products/%d", doomed.ID), token, nil).want(http.StatusNoContent)

	if keys := e.objectKeys(doomedPrefix); len(keys) != 0 {
		t.Errorf("files of the deleted product must be removed from MinIO: %v", keys)
	}
	if n := e.count("SELECT count(*) FROM product_images WHERE product_id = $1", doomed.ID); n != 0 {
		t.Errorf("image rows must be removed with the product (ON DELETE CASCADE), %d left", n)
	}
	if status, _, _ := httpGet(t, firstURL); status != http.StatusNotFound {
		t.Errorf("image of deleted product: status = %d, want 404", status)
	}

	// чужие файлы не пострадали
	if n := len(e.objectKeys(fmt.Sprintf("products/%d/", kept.ID))); n != 1 {
		t.Errorf("the other product must keep its file, has %d", n)
	}
}

func TestImageCountLimitOnRealDatabase(t *testing.T) {
	e := newEnv(t)
	token := e.newUser("owner@example.com")
	p := e.createProduct(token, "Many photos", 1000, 1)

	for i := 0; i < 10; i++ {
		e.upload(p.ID, token, "photo.png", tinyPNG).want(http.StatusCreated)
	}
	e.upload(p.ID, token, "photo.png", tinyPNG).want(http.StatusConflict)

	prefix := fmt.Sprintf("products/%d/", p.ID)
	if n := len(e.objectKeys(prefix)); n != 10 {
		t.Errorf("storage has %d files, want 10 (the rejected upload must be cleaned up)", n)
	}
	if n := e.count("SELECT count(*) FROM product_images WHERE product_id = $1", p.ID); n != 10 {
		t.Errorf("database has %d rows, want 10", n)
	}
}

func TestImageSizeLimit(t *testing.T) {
	e := newEnv(t)
	token := e.newUser("owner@example.com")
	p := e.createProduct(token, "Big photos", 1000, 1)

	atLimit := make([]byte, 5<<20) // ровно 5 МБ, начинается как настоящий PNG
	copy(atLimit, tinyPNG)
	e.upload(p.ID, token, "big.png", atLimit).want(http.StatusCreated)

	tooBig := make([]byte, 5<<20+1) // на байт больше
	copy(tooBig, tinyPNG)
	e.upload(p.ID, token, "bigger.png", tooBig).want(http.StatusRequestEntityTooLarge)

	if n := len(e.objectKeys(fmt.Sprintf("products/%d/", p.ID))); n != 1 {
		t.Errorf("storage has %d files, want 1", n)
	}
}
