-- +goose Up
-- How fast the camera turned while it captured a frame, in degrees per
-- second, from the gyro of cameras that record one (ZED). Null for other
-- frames.
ALTER TABLE frames ADD COLUMN angular_rate real;
-- The camera turned fast enough to blur the frame, so tracking doesn't anchor
-- to keypoints labeled on it and exports can leave it out.
ALTER TABLE frames ADD COLUMN blurry boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE frames DROP COLUMN blurry;
ALTER TABLE frames DROP COLUMN angular_rate;
