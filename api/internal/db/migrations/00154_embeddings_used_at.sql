-- +goose Up
-- When a GPU task last carried the clip's embeddings, or when they were
-- computed if no task has since. NULL while the clip has none. Equal to
-- embedded_at until a task reads them.
ALTER TABLE clips ADD COLUMN embeddings_used_at timestamptz;
UPDATE clips SET embeddings_used_at = embedded_at WHERE embedded_at IS NOT NULL;

-- +goose Down
ALTER TABLE clips DROP COLUMN embeddings_used_at;
