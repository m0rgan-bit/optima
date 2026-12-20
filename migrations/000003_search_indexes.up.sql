-- pg_trgm позволяет искать по части слова (ILIKE '%текст%') с помощью индекса
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX products_title_trgm_idx ON products USING gin (title gin_trgm_ops);

-- для фильтра по диапазону цен
CREATE INDEX products_price_idx ON products (price);
