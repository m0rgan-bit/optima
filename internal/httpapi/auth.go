package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/m0rgan-bit/optima/internal/auth"
	"github.com/m0rgan-bit/optima/internal/db"
)

const (
	dbTimeout       = 3 * time.Second
	uniqueViolation = "23505" // код ошибки PostgreSQL «нарушена уникальность»
)

// UserStore — то, что нужно обработчикам от слоя данных (подходит *db.Queries).
type UserStore interface {
	CreateUser(ctx context.Context, arg db.CreateUserParams) (db.User, error)
	GetUserByEmail(ctx context.Context, email string) (db.User, error)
	GetUserByID(ctx context.Context, id int64) (db.User, error)
}

// TokenService — выпуск и проверка токенов (подходит *auth.TokenManager).
type TokenService interface {
	Issue(userID int64) (string, error)
	Parse(token string) (int64, error)
}

type authHandlers struct {
	users  UserStore
	tokens TokenService
	log    *slog.Logger
}

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// userResponse — публичное представление пользователя. Хеша пароля здесь нет намеренно.
type userResponse struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

func toUserResponse(u db.User) userResponse {
	return userResponse{ID: u.ID, Email: u.Email, CreatedAt: u.CreatedAt}
}

func (h *authHandlers) register(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if msg := validateEmail(email); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := validatePassword(in.Password); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		h.log.Error("hash password failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	user, err := h.users.CreateUser(ctx, db.CreateUserParams{Email: email, PasswordHash: hash})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			writeError(w, http.StatusConflict, "email is already registered")
			return
		}
		h.log.Error("create user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, toUserResponse(user))
}

func (h *authHandlers) login(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if err := decodeJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if email == "" || in.Password == "" {
		writeError(w, http.StatusBadRequest, "email and password are required")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	user, err := h.users.GetUserByEmail(ctx, email)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Такого email нет. Всё равно «проверяем» пароль, чтобы ответ шёл столько же времени,
		// как и для существующего email: иначе по скорости ответа можно угадать, кто зарегистрирован.
		auth.CheckPassword(dummyHash(), in.Password)
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	case err != nil:
		h.log.Error("get user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	if !auth.CheckPassword(user.PasswordHash, in.Password) {
		writeError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}

	token, err := h.tokens.Issue(user.ID)
	if err != nil {
		h.log.Error("issue token failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"access_token": token, "token_type": "Bearer"})
}

func (h *authHandlers) me(w http.ResponseWriter, r *http.Request) {
	id, ok := userIDFromContext(r.Context())
	if !ok {
		unauthorized(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
	defer cancel()
	user, err := h.users.GetUserByID(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		unauthorized(w) // токен верный, но пользователя уже нет
		return
	case err != nil:
		h.log.Error("get user failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, toUserResponse(user))
}

var (
	dummyOnce      sync.Once
	dummyHashValue string
)

// dummyHash — настоящий bcrypt-хеш случайного пароля, нужен только для выравнивания времени ответа.
func dummyHash() string {
	dummyOnce.Do(func() {
		dummyHashValue, _ = auth.HashPassword("dummy-password-for-timing")
	})
	return dummyHashValue
}
