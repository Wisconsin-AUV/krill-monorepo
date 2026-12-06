-- +goose Up
-- size is a label type's real longest side in meters, and field_of_view a
-- video's horizontal field of view underwater in degrees. With both, an
-- object's distance follows from how large its box is, and the underwater
-- augmentation adds water to match. NULL is unknown.
ALTER TABLE label_types ADD COLUMN size double precision CHECK (size > 0);

ALTER TABLE videos ADD COLUMN field_of_view double precision CHECK (field_of_view > 0 AND field_of_view < 180);

-- +goose Down
ALTER TABLE videos DROP COLUMN field_of_view;
ALTER TABLE label_types DROP COLUMN size;
