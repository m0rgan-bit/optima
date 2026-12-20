package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestLikePattern(t *testing.T) {
	cases := map[string]string{
		"dress": "%dress%",
		"50%":   `%50\%%`,
		"a_b":   `%a\_b%`,
		`a\b`:   `%a\\b%`,
		"":      "%%",
	}
	for in, want := range cases {
		if got := likePattern(in); got != want {
			t.Errorf("likePattern(%q) = %q, want %q", in, got, want)
		}
	}
}

type seedItem struct {
	title    string
	price    int64
	category int64
}

func (e *productEnv) seed(t *testing.T, token string, items ...seedItem) {
	t.Helper()
	for _, it := range items {
		e.createProduct(t, token, map[string]any{
			"title": it.title, "description": "", "price": it.price, "category_id": it.category,
		})
	}
}

func (e *productEnv) list(t *testing.T, query string) productListResponse {
	t.Helper()
	rec := e.do(http.MethodGet, "/api/products?"+query, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/products?%s: status = %d; body: %s", query, rec.Code, rec.Body)
	}
	return decodeBody[productListResponse](t, rec)
}

// assertTitles сравнивает названия найденных товаров без учёта порядка.
func assertTitles(t *testing.T, query string, got productListResponse, want ...string) {
	t.Helper()
	titles := make([]string, 0, len(got.Items))
	for _, it := range got.Items {
		titles = append(titles, it.Title)
	}
	slices.Sort(titles)
	slices.Sort(want)
	if !slices.Equal(titles, want) {
		t.Errorf("?%s: got %q, want %q", query, titles, want)
	}
	if got.Total != int64(len(want)) {
		t.Errorf("?%s: total = %d, want %d", query, got.Total, len(want))
	}
}

func TestSearchByPartOfTitleIgnoresCase(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.seed(t, token,
		seedItem{"Red Dress", 1000, 2},
		seedItem{"Blue jeans", 1000, 2},
		seedItem{"Dress shoes", 1000, 1},
		seedItem{"Красное ПЛАТЬЕ", 1000, 2},
	)

	cases := map[string][]string{
		"dress":  {"Red Dress", "Dress shoes"},
		"DRESS":  {"Red Dress", "Dress shoes"},
		"ress":   {"Red Dress", "Dress shoes"}, // часть слова
		"jean":   {"Blue jeans"},
		"платье": {"Красное ПЛАТЬЕ"},
		"zzz":    {},
	}
	for term, want := range cases {
		query := "q=" + url.QueryEscape(term)
		assertTitles(t, query, e.list(t, query), want...)
	}
}

func TestSearchTreatsWildcardsAsText(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.seed(t, token,
		seedItem{"100% cotton", 1000, 1},
		seedItem{"Cotton shirt", 1000, 1},
		seedItem{"a_b", 1000, 1},
		seedItem{"axb", 1000, 1},
	)

	assertTitles(t, "q=%25", e.list(t, "q="+url.QueryEscape("%")), "100% cotton")
	assertTitles(t, "q=_", e.list(t, "q="+url.QueryEscape("_")), "a_b")
}

func TestEmptySearchIsIgnored(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.seed(t, token, seedItem{"One", 1, 1}, seedItem{"Two", 1, 1})

	for _, query := range []string{"q=", "q=%20%20", ""} {
		if got := e.list(t, query); got.Total != 2 {
			t.Errorf("?%s: total = %d, want 2 (empty search must not filter)", query, got.Total)
		}
	}
}

func TestFilterByCategory(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.seed(t, token,
		seedItem{"Phone", 1000, 1},
		seedItem{"Dress", 1000, 2},
		seedItem{"Laptop", 1000, 1},
	)

	assertTitles(t, "category_id=1", e.list(t, "category_id=1"), "Phone", "Laptop")
	assertTitles(t, "category_id=2", e.list(t, "category_id=2"), "Dress")
	assertTitles(t, "category_id=999", e.list(t, "category_id=999")) // нет такой категории: просто пусто
}

func TestFilterByPriceRange(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	e.seed(t, token,
		seedItem{"Cheap", 1000, 1},
		seedItem{"Middle", 5000, 1},
		seedItem{"Expensive", 9000, 1},
	)

	assertTitles(t, "min_price=2000", e.list(t, "min_price=2000"), "Middle", "Expensive")
	assertTitles(t, "max_price=6000", e.list(t, "max_price=6000"), "Cheap", "Middle")
	assertTitles(t, "range", e.list(t, "min_price=2000&max_price=6000"), "Middle")
	assertTitles(t, "bounds are inclusive", e.list(t, "min_price=5000&max_price=5000"), "Middle")
	assertTitles(t, "min_price=0", e.list(t, "min_price=0"), "Cheap", "Middle", "Expensive")
}

func TestCombinedFiltersWithPagination(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")
	for i := 1; i <= 12; i++ { // подходят под все условия
		e.seed(t, token, seedItem{fmt.Sprintf("Dress %d", i), 2000, 2})
	}
	e.seed(t, token,
		seedItem{"Dress in wrong category", 2000, 1},
		seedItem{"Dress too cheap", 100, 2},
		seedItem{"Dress too expensive", 99000, 2},
		seedItem{"Jeans", 2000, 2},
	)

	query := "q=dress&category_id=2&min_price=1000&max_price=5000&per_page=5"
	p1 := e.list(t, query)
	if p1.Total != 12 || p1.TotalPages != 3 || len(p1.Items) != 5 {
		t.Errorf("page 1: total=%d pages=%d items=%d; want 12, 3, 5", p1.Total, p1.TotalPages, len(p1.Items))
	}
	p3 := e.list(t, query+"&page=3")
	if len(p3.Items) != 2 {
		t.Errorf("page 3: items=%d, want 2", len(p3.Items))
	}
	for _, it := range p1.Items {
		if !strings.HasPrefix(it.Title, "Dress ") || it.Category.ID != 2 {
			t.Errorf("item does not match the filters: %+v", it)
		}
	}
}

func TestInvalidFiltersAreRejected(t *testing.T) {
	e := newProductEnv(t)
	for _, query := range []string{
		"category_id=0", "category_id=-1", "category_id=abc",
		"min_price=-1", "min_price=abc", "min_price=1.5",
		"max_price=abc", fmt.Sprintf("max_price=%d", int64(maxPriceKopecks)+1),
		"min_price=5000&max_price=1000",
		"q=" + strings.Repeat("a", maxSearchRunes+1),
	} {
		if rec := e.do(http.MethodGet, "/api/products?"+query, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s: status = %d, want 400", query, rec.Code)
		}
	}
}

// Windows-терминал может отправить русские буквы в cp1251 (байты ef eb e0 вместо UTF-8).
// Такие данные должны отвергаться с 400, а не портить базу или вызывать 500.
func TestInvalidTextIsRejected(t *testing.T) {
	e := newProductEnv(t)
	token := e.newUser(t, "seller@example.com")

	for _, query := range []string{"q=%EF%EB%E0", "q=a%00b"} {
		if rec := e.do(http.MethodGet, "/api/products?"+query, "", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s: status = %d, want 400", query, rec.Code)
		}
	}

	bodies := map[string]string{
		"cp1251 bytes in title": "{\"title\":\"\xef\xeb\xe0\",\"price\":100,\"category_id\":1}",
		"NUL in title":          `{"title":"a\u0000b","price":100,"category_id":1}`,
		"NUL in description":    `{"title":"ok","description":"x\u0000y","price":100,"category_id":1}`,
	}
	for name, body := range bodies {
		if rec := e.do(http.MethodPost, "/api/products", token, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body: %s", name, rec.Code, rec.Body)
		}
	}
	if len(e.products.items) != 0 {
		t.Error("nothing must be stored for invalid text")
	}
}
