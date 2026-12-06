-- +goose Up
-- The serial of the ZED camera an SVO2 recording came from, which picks the
-- calibration its frames need.
ALTER TABLE videos ADD COLUMN camera_serial text;
-- When the camera captured a frame, in nanoseconds since the Unix epoch. Only
-- sources that record it per frame (SVO2) have one; other videos only have
-- their frame rate.
ALTER TABLE frames ADD COLUMN timestamp_ns bigint;

-- +goose Down
ALTER TABLE frames DROP COLUMN timestamp_ns;
ALTER TABLE videos DROP COLUMN camera_serial;
