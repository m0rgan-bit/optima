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
