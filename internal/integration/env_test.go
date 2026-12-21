//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/m0rgan-bit/optima/internal/auth"
	"github.com/m0rgan-bit/optima/internal/config"
	"github.com/m0rgan-bit/optima/internal/database"
	"github.com/m0rgan-bit/optima/internal/db"
	"github.com/m0rgan-bit/optima/internal/httpapi"
	"github.com/m0rgan-bit/optima/internal/storage"
)

const testPassword = "password123"

// tinyPNG — настоящая PNG-картинка 1x1 пиксель (70 байт).
var tinyPNG = mustDecodeBase64("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")

func mustDecodeBase64(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// env — одно изолированное окружение: своя база, свой бакет и настоящий HTTP-сервер приложения.
type env struct {
	t         *testing.T
	srv       *httptest.Server
	pool      *pgxpool.Pool
	mc        *minio.Client
	bucket    string
	publicURL string
}

// newEnv создаёт временную базу и бакет и поднимает приложение так же, как это делает main.go.
// После теста всё удаляется.
func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()

	// Значения по умолчанию совпадают с .env.example и docker-compose.yml.
	adminURL := getenv("TEST_DATABASE_URL", "postgres://optima:optima_dev_password@localhost:5432/optima?sslmode=disable")
	endpoint := getenv("TEST_MINIO_ENDPOINT", "localhost:9000")
	accessKey := getenv("TEST_MINIO_USER", "optima_minio")
	secretKey := getenv("TEST_MINIO_PASSWORD", "optima_minio_secret")
	publicURL := getenv("TEST_MINIO_PUBLIC_URL", "http://"+endpoint)

	suffix := randomHex(t, 4)
	dbName := "optima_it_" + suffix
	bucket := "optima-it-" + suffix

	// 1. временная база
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("cannot connect to PostgreSQL (start it with: docker compose up -d postgres minio): %v", err)
	}
	_, err = admin.Exec(ctx, "CREATE DATABASE "+dbName)
	_ = admin.Close(ctx)
	if err != nil {
		t.Fatalf("create temporary database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), adminURL)
		if err != nil {
			t.Logf("cleanup: cannot connect to drop %s: %v", dbName, err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+dbName+" WITH (FORCE)"); err != nil {
			t.Logf("cleanup: drop %s: %v", dbName, err)
		}
	})

	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatalf("parse TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + dbName
	dbURL := u.String()

	if err := database.Migrate(dbURL); err != nil {
		t.Fatalf("migrate temporary database: %v", err)
	}
	pool, err := database.NewPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to temporary database: %v", err)
	}
	t.Cleanup(pool.Close)

	// 2. временный бакет (storage.New сам его создаёт и делает файлы доступными для чтения)
	files, err := storage.New(ctx, config.Config{
		MinIOEndpoint:  endpoint,
		MinIOAccessKey: accessKey,
		MinIOSecretKey: secretKey,
		MinIOBucket:    bucket,
		MinIOUseSSL:    false,
		MinIOPublicURL: publicURL,
	})
	if err != nil {
		t.Fatalf("cannot connect to MinIO (start it with: docker compose up -d postgres minio): %v", err)
	}
	mc, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, "")})
	if err != nil {
		t.Fatalf("minio client: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for obj := range mc.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true}) {
			if obj.Err != nil {
				break
			}
			_ = mc.RemoveObject(ctx, bucket, obj.Key, minio.RemoveObjectOptions{})
		}
		_ = mc.RemoveBucket(ctx, bucket)
	})

	// 3. приложение
	queries := db.New(pool)
	tokens, err := auth.NewTokenManager("integration-test-secret-that-is-long-enough", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewRouter(httpapi.Deps{
		DB:         pool,
		Categories: queries,
		Users:      queries,
		Products:   queries,
		Images:     queries,
		Files:      files,
		Tokens:     tokens,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return &env{t: t, srv: srv, pool: pool, mc: mc, bucket: bucket, publicURL: publicURL}
}

// ---- HTTP-помощники ----

type resp struct {
	t      *testing.T
	Status int
	Body   []byte
}

func (r resp) want(status int) resp {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("status = %d, want %d; body: %s", r.Status, status, r.Body)
	}
	return r
}

func (r resp) decode(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("bad JSON %q: %v", r.Body, err)
	}
}

func (e *env) send(req *http.Request) resp {
	e.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatalf("read response: %v", err)
	}
	return resp{t: e.t, Status: res.StatusCode, Body: body}
}

// do отправляет запрос. body может быть nil, готовой JSON-строкой или объектом.
func (e *env) do(method, path, token string, body any) resp {
	e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		e.t.Fatal(err)
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return e.send(req)
}

func (e *env) upload(productID int64, token, filename string, content []byte) resp {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		e.t.Fatal(err)
	}
	_, _ = part.Write(content)
	_ = mw.Close()

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/products/%d/images", e.srv.URL, productID), &buf)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return e.send(req)
}

// httpGet — обычный запрос «из браузера»: без токена, напрямую по адресу.
func httpGet(t *testing.T, rawURL string) (status int, body []byte, contentType string) {
	t.Helper()
	res, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer res.Body.Close()
	body, _ = io.ReadAll(res.Body)
	return res.StatusCode, body, res.Header.Get("Content-Type")
}

// ---- типы ответов API ----

type image struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
}

type product struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Price       int64  `json:"price"`
	Category    struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"category"`
	Seller struct {
		ID int64 `json:"id"`
	} `json:"seller"`
	Images []image `json:"images"`
}

type productList struct {
	Items      []product `json:"items"`
	Page       int       `json:"page"`
	PerPage    int       `json:"per_page"`
	Total      int64     `json:"total"`
	TotalPages int64     `json:"total_pages"`
}

// ---- сценарные помощники ----

// newUser регистрирует пользователя и возвращает его токен.
func (e *env) newUser(email string) string {
	e.t.Helper()
	e.do(http.MethodPost, "/api/auth/register", "", map[string]string{"email": email, "password": testPassword}).want(http.StatusCreated)
	var out struct {
		AccessToken string `json:"access_token"`
	}
	e.do(http.MethodPost, "/api/auth/login", "", map[string]string{"email": email, "password": testPassword}).
		want(http.StatusOK).decode(&out)
	if out.AccessToken == "" {
		e.t.Fatal("login returned no token")
	}
	return out.AccessToken
}

func (e *env) createProduct(token, title string, price, categoryID int64) product {
	e.t.Helper()
	var p product
	e.do(http.MethodPost, "/api/products", token, map[string]any{
		"title": title, "description": "", "price": price, "category_id": categoryID,
	}).want(http.StatusCreated).decode(&p)
	return p
}

func (e *env) search(q url.Values) productList {
	e.t.Helper()
	var l productList
	e.do(http.MethodGet, "/api/products?"+q.Encode(), "", nil).want(http.StatusOK).decode(&l)
	return l
}

// objectKeys возвращает ключи файлов в MinIO с данным префиксом (проверка напрямую в хранилище).
func (e *env) objectKeys(prefix string) []string {
	e.t.Helper()
	var keys []string
	for obj := range e.mc.ListObjects(context.Background(), e.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			e.t.Fatalf("list objects: %v", obj.Err)
		}
		keys = append(keys, obj.Key)
	}
	return keys
}

// count выполняет SQL-запрос напрямую в базе (проверка того, что реально лежит в таблицах).
func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}
	return n
}

func (e *env) queryString(query string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&s); err != nil {
		e.t.Fatalf("query %q: %v", query, err)
	}
	return s
}
