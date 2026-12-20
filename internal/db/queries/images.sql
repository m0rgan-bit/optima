-- name: CreateProductImage :one
-- Вставка выполняется, только если у товара меньше max_images картинок.
-- Если лимит достигнут, строка не вставляется и запрос возвращает pgx.ErrNoRows.
INSERT INTO product_images (product_id, object_key, content_type, size_bytes)
SELECT sqlc.arg(product_id)::bigint, sqlc.arg(object_key)::text, sqlc.arg(content_type)::text, sqlc.arg(size_bytes)::bigint
WHERE (SELECT count(*) FROM product_images WHERE product_id = sqlc.arg(product_id)::bigint) < sqlc.arg(max_images)::bigint
RETURNING *;

-- name: ListImagesForProducts :many
-- Картинки сразу для нескольких товаров одним запросом (так список товаров не делает по запросу на каждый товар).
SELECT * FROM product_images
WHERE product_id = ANY(sqlc.arg(product_ids)::bigint[])
ORDER BY product_id, id;

-- name: DeleteProductImage :one
-- Удаляет картинку, только если она принадлежит товару И товар принадлежит продавцу.
-- Возвращает ключ файла в MinIO; если ничего не удалено — pgx.ErrNoRows.
DELETE FROM product_images
WHERE id = sqlc.arg(id)::bigint
  AND product_id = sqlc.arg(product_id)::bigint
  AND EXISTS (
      SELECT 1 FROM products
      WHERE products.id = sqlc.arg(product_id)::bigint
        AND products.seller_id = sqlc.arg(seller_id)::bigint
  )
RETURNING object_key;

-- name: ListProductImageKeys :many
SELECT object_key FROM product_images WHERE product_id = sqlc.arg(product_id)::bigint;
