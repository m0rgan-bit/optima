-- name: CreateProduct :one
INSERT INTO products (seller_id, category_id, title, description, price)
VALUES (sqlc.arg(seller_id), sqlc.arg(category_id), sqlc.arg(title), sqlc.arg(description), sqlc.arg(price))
RETURNING id;

-- name: GetProduct :one
SELECT p.id, p.seller_id, p.category_id, c.name AS category_name,
       p.title, p.description, p.price, p.created_at, p.updated_at
FROM products p
JOIN categories c ON c.id = p.category_id
WHERE p.id = sqlc.arg(id);

-- name: UpdateProduct :execrows
-- Условие seller_id делает проверку прав частью запроса: чужой товар не изменится.
UPDATE products
SET category_id = sqlc.arg(category_id),
    title       = sqlc.arg(title),
    description = sqlc.arg(description),
    price       = sqlc.arg(price),
    updated_at  = now()
WHERE id = sqlc.arg(id) AND seller_id = sqlc.arg(seller_id);

-- name: DeleteProduct :execrows
DELETE FROM products
WHERE id = sqlc.arg(id) AND seller_id = sqlc.arg(seller_id);

-- name: ListProducts :many
-- Все фильтры необязательные: если параметр NULL, условие пропускается.
SELECT p.id, p.seller_id, p.category_id, c.name AS category_name,
       p.title, p.description, p.price, p.created_at, p.updated_at
FROM products p
JOIN categories c ON c.id = p.category_id
WHERE (sqlc.narg(title_pattern)::text IS NULL OR p.title ILIKE sqlc.narg(title_pattern)::text)
  AND (sqlc.narg(category_id)::bigint IS NULL OR p.category_id = sqlc.narg(category_id)::bigint)
  AND (sqlc.narg(min_price)::bigint IS NULL OR p.price >= sqlc.narg(min_price)::bigint)
  AND (sqlc.narg(max_price)::bigint IS NULL OR p.price <= sqlc.narg(max_price)::bigint)
ORDER BY p.created_at DESC, p.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountProducts :one
-- Те же фильтры, что в ListProducts: общее число найденных товаров для пагинации.
SELECT count(*)
FROM products p
WHERE (sqlc.narg(title_pattern)::text IS NULL OR p.title ILIKE sqlc.narg(title_pattern)::text)
  AND (sqlc.narg(category_id)::bigint IS NULL OR p.category_id = sqlc.narg(category_id)::bigint)
  AND (sqlc.narg(min_price)::bigint IS NULL OR p.price >= sqlc.narg(min_price)::bigint)
  AND (sqlc.narg(max_price)::bigint IS NULL OR p.price <= sqlc.narg(max_price)::bigint);
