-- +goose Up
-- The camera profile version a video's frames are being corrected with again.
-- recorrect_replaced is set once that starts replacing frames. If it stops
-- after that, both stay set: the frames are then a mix of both versions while
-- the labels still match camera_profile_version_id, and only finishing the
-- re-correction makes them agree again.
ALTER TABLE videos
    ADD COLUMN recorrect_version_id bigint REFERENCES camera_profile_versions (id),
    ADD COLUMN recorrect_replaced boolean NOT NULL DEFAULT false;

ALTER TABLE content_jobs DROP CONSTRAINT content_jobs_kind_check;
ALTER TABLE content_jobs ADD CONSTRAINT content_jobs_kind_check
    CHECK (kind IN ('reextract', 'embed', 'purge', 'recorrect'));

-- +goose Down
DELETE FROM content_jobs WHERE kind = 'recorrect';
ALTER TABLE content_jobs DROP CONSTRAINT content_jobs_kind_check;
ALTER TABLE content_jobs ADD CONSTRAINT content_jobs_kind_check
    CHECK (kind IN ('reextract', 'embed', 'purge'));

ALTER TABLE videos DROP COLUMN recorrect_replaced, DROP COLUMN recorrect_version_id;
