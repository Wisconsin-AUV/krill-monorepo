-- +goose Up
-- When the clip's embeddings were last deleted. An embed job that started
-- before then throws its result away, so a clip never ends up marked
-- embedded with some of its embeddings gone.
ALTER TABLE clips ADD COLUMN embeddings_cleared_at timestamptz;

ALTER TABLE content_jobs DROP CONSTRAINT content_jobs_kind_check;
ALTER TABLE content_jobs ADD CONSTRAINT content_jobs_kind_check
    CHECK (kind IN ('reextract', 'embed', 'purge', 'recorrect', 'delete_embeddings'));

-- +goose Down
DELETE FROM content_jobs WHERE kind = 'delete_embeddings';
ALTER TABLE content_jobs DROP CONSTRAINT content_jobs_kind_check;
ALTER TABLE content_jobs ADD CONSTRAINT content_jobs_kind_check
    CHECK (kind IN ('reextract', 'embed', 'purge', 'recorrect'));

ALTER TABLE clips DROP COLUMN embeddings_cleared_at;
