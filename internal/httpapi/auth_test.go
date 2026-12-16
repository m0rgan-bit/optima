package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// ---- заглушки вместо настоящей базы ----

type fakeUsers struct {
	byID map[int64]db.User
	next int64
	err  error // если задана, любой метод вернёт эту ошибку
}

func newFakeUsers() *fakeUsers { return &fakeUsers{byID: map[int64]db.User{}, next: 1} }

func (f *fakeUsers) CreateUser(_ context.Context, arg db.CreateUserParams) (db.User, error) {
	if f.err != nil {
		return db.User{}, f.err
	}
	for _, u := range f.byID {
		if strings.EqualFold(u.Email, arg.Email) {
			// так PostgreSQL сообщает о нарушении уникального индекса
			return db.User{}, &pgconn.PgError{Code: uniqueViolation}
		}
	}
	u := db.User{ID: f.next, Email: arg.Email, PasswordHash: arg.PasswordHash, CreatedAt: time.Now()}
	f.byID[u.ID] = u
	f.next++
	return u, nil
}

func (f *fakeUsers) GetUserByEmail(_ context.Context, email string) (db.User, error) {
	if f.err != nil {
		return db.User{}, f.err
	}
	for _, u := range f.byID {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return db.User{}, pgx.ErrNoRows
}

func (f *fakeUsers) GetUserByID(_ context.Context, id int64) (db.User, error) {
	if f.err != nil {
		return db.User{}, f.err
	}
	if u, ok := f.byID[id]; ok {
		return u, nil
	}
	return db.User{}, pgx.ErrNoRows
}

type okPinger struct{}

func (okPinger) Ping(context.Context) error { return nil }

type noCategories struct{}

func (noCategories) ListCategories(context.Context) ([]db.Category, error) { return nil, nil }

// ---- тестовое окружение ----

type testEnv struct {
	h      http.Handler
	users  *fakeUsers
	tokens *auth.TokenManager
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	tm, err := auth.NewTokenManager("test-secret-that-is-at-least-32-characters-long", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	users := newFakeUsers()
	h := NewRouter(Deps{
		DB:         okPinger{},
		Categories: noCategories{},
		Users:      users,
		Tokens:     tm,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return &testEnv{h: h, users: users, tokens: tm}
}

// do отправляет запрос. body может быть nil, готовой строкой или объектом (превратится в JSON).
func (e *testEnv) do(method, path, token string, body any) *httptest.ResponseRecorder {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) register(email, password string) *httptest.ResponseRecorder {
	return e.do(http.MethodPost, "/api/auth/register", "", map[string]string{"email": email, "password": password})
}

func (e *testEnv) login(email, password string) *httptest.ResponseRecorder {
	return e.do(http.MethodPost, "/api/auth/login", "", map[string]string{"email": email, "password": password})
}

func (e *testEnv) mustLogin(t *testing.T, email, password string) string {
	t.Helper()
	rec := e.login(email, password)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200; body: %s", rec.Code, rec.Body)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.AccessToken == "" {
		t.Fatalf("no access_token in response: %s", rec.Body)
	}
	return out.AccessToken
}

// ---- регистрация ----

func TestRegisterSuccess(t *testing.T) {
	e := newEnv(t)
	rec := e.register("Test@Example.com", "password123")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body: %s", rec.Code, rec.Body)
	}
	var out userResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Email != "test@example.com" {
		t.Errorf("email = %q, want lower-cased %q", out.Email, "test@example.com")
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "password") {
		t.Errorf("response must not contain password data: %s", rec.Body)
	}
}

func TestRegisterStoresHashNotPassword(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")

	stored := e.users.byID[1].PasswordHash
	if stored == "password123" || !strings.HasPrefix(stored, "$2") {
		t.Errorf("stored value %q is not a bcrypt hash", stored)
	}
}

func TestRegisterDuplicateEmailIsConflict(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")

	rec := e.register("A@EXAMPLE.COM", "another-password") // другой регистр — тот же email
	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
}

func TestRegisterValidation(t *testing.T) {
	cases := []struct {
		name string
		body any
	}{
		{"invalid email", map[string]string{"email": "not-an-email", "password": "password123"}},
		{"email with display name", map[string]string{"email": "Bob <bob@example.com>", "password": "password123"}},
		{"short password", map[string]string{"email": "a@example.com", "password": "short"}},
		{"password longer than 72 bytes", map[string]string{"email": "a@example.com", "password": strings.Repeat("a", 73)}},
		{"missing fields", map[string]string{}},
		{"not json", "this is not json"},
		{"unknown field", `{"email":"a@example.com","password":"password123","admin":true}`},
		{"two json objects", `{"email":"a@example.com","password":"password123"}{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.do(http.MethodPost, "/api/auth/register", "", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400; body: %s", rec.Code, rec.Body)
			}
			if len(e.users.byID) != 0 {
				t.Error("user must not be created on invalid input")
			}
		})
	}
}

func TestRegisterStoreErrorHidesDetails(t *testing.T) {
	e := newEnv(t)
	e.users.err = errors.New("connection to secret-host:5432 refused")

	rec := e.register("a@example.com", "password123")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "secret-host") {
		t.Errorf("internal error details leaked to client: %s", rec.Body)
	}
}

// ---- вход ----

func TestLoginSuccessReturnsValidToken(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")

	token := e.mustLogin(t, "a@example.com", "password123")
	id, err := e.tokens.Parse(token)
	if err != nil || id != 1 {
		t.Errorf("token parses to id=%d err=%v, want id=1", id, err)
	}
}

func TestLoginEmailIsCaseInsensitive(t *testing.T) {
	e := newEnv(t)
	e.register("Mixed@Example.com", "password123")
	e.mustLogin(t, "MIXED@example.COM", "password123")
}

func TestLoginWrongPasswordAndUnknownEmailLookTheSame(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")

	wrongPass := e.login("a@example.com", "wrong-password")
	unknown := e.login("nobody@example.com", "password123")

	if wrongPass.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("statuses = %d and %d, want both 401", wrongPass.Code, unknown.Code)
	}
	if wrongPass.Body.String() != unknown.Body.String() {
		t.Errorf("responses differ, this lets attackers find registered emails:\n%s\n%s", wrongPass.Body, unknown.Body)
	}
}

func TestLoginMissingFields(t *testing.T) {
	e := newEnv(t)
	if rec := e.login("", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

// ---- защищённый адрес /api/auth/me ----

func TestMeRequiresValidToken(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")
	validToken := e.mustLogin(t, "a@example.com", "password123")
	tokenOfDeletedUser, _ := e.tokens.Issue(999) // подпись верная, но такого пользователя нет

	cases := []struct {
		name   string
		header string
		want   int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"garbage token", "Bearer garbage", http.StatusUnauthorized},
		{"wrong scheme", "Basic " + validToken, http.StatusUnauthorized},
		{"token without scheme", validToken, http.StatusUnauthorized},
		{"empty bearer", "Bearer ", http.StatusUnauthorized},
		{"user no longer exists", "Bearer " + tokenOfDeletedUser, http.StatusUnauthorized},
		{"valid token", "Bearer " + validToken, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestMeReturnsCurrentUserWithoutHash(t *testing.T) {
	e := newEnv(t)
	e.register("a@example.com", "password123")
	token := e.mustLogin(t, "a@example.com", "password123")

	rec := e.do(http.MethodGet, "/api/auth/me", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var out userResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Email != "a@example.com" {
		t.Errorf("unexpected response: %s", rec.Body)
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "password") {
		t.Errorf("response must not contain password data: %s", rec.Body)
	}
}
