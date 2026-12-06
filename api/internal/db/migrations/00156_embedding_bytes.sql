-- +goose Up
-- What the clip's embeddings take in storage, measured when they were
-- computed. NULL while the clip has none, and for clips embedded before this
-- column until they are measured.
ALTER TABLE clips ADD COLUMN embedding_bytes bigint;

-- +goose Down
ALTER TABLE clips DROP COLUMN embedding_bytes;
