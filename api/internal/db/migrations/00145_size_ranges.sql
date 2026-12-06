-- +goose Up
-- The longest side, in meters, a label type's objects can really have. A box
-- whose depth puts it outside is sent to review. NULL takes the bound from
-- size, with slack for depth and box errors.
ALTER TABLE label_types
    ADD COLUMN size_min double precision CHECK (size_min > 0),
    ADD COLUMN size_max double precision CHECK (size_max > 0),
    ADD CONSTRAINT label_types_size_range_check CHECK (size_min <= size_max);

ALTER TABLE reviews DROP CONSTRAINT reviews_reason_check;
ALTER TABLE reviews ADD CONSTRAINT reviews_reason_check
    CHECK (reason IN ('flagged', 'low_accuracy', 'drift', 'size'));
-- What a reviewer should look at, for reviews queued automatically.
ALTER TABLE reviews ADD COLUMN detail text NOT NULL DEFAULT '';

-- +goose Down
DELETE FROM reviews WHERE reason = 'size';
ALTER TABLE reviews DROP COLUMN detail;
ALTER TABLE reviews DROP CONSTRAINT reviews_reason_check;
ALTER TABLE reviews ADD CONSTRAINT reviews_reason_check
    CHECK (reason IN ('flagged', 'low_accuracy', 'drift'));
ALTER TABLE label_types DROP CONSTRAINT label_types_size_range_check,
    DROP COLUMN size_max, DROP COLUMN size_min;
