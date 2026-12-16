-- name: CreateUser :one
INSERT INTO users (email, password_hash)
VALUES (sqlc.arg(email), sqlc.arg(password_hash))
RETURNING *;

-- name: GetUserByEmail :one
-- lower() с обеих сторон: поиск не зависит от регистра и использует индекс users_email_lower_key
SELECT * FROM users WHERE lower(email) = lower(sqlc.arg(email));

-- name: GetUserByID :one
SELECT * FROM users WHERE id = sqlc.arg(id);
