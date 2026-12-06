-- +goose Up
-- How SVO2 frames from one ZED camera are corrected: its factory calibration
-- file plus the settings Krill applies on top. Saving a profile adds a
-- version rather than changing one, so a video's frames can always be traced
-- back through the correction they went through.
CREATE TABLE camera_profile_versions (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    serial text NOT NULL,
    version integer NOT NULL,
    conf text NOT NULL,
    conf_filename text NOT NULL DEFAULT '',
    rectify boolean NOT NULL,
    snell boolean NOT NULL,
    refractive_index double precision NOT NULL DEFAULT 1.333,
    -- 0 picks the shortest focal length the raw frame covers.
    water_focal_length double precision NOT NULL DEFAULT 0,
    -- Null centers the water pinhole on the frame.
    center_x double precision,
    center_y double precision,
    created_by uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (serial, version),
    CHECK ((center_x IS NULL) = (center_y IS NULL))
);

ALTER TABLE videos ADD COLUMN camera_profile_version_id bigint REFERENCES camera_profile_versions (id);

-- +goose Down
ALTER TABLE videos DROP COLUMN camera_profile_version_id;
DROP TABLE camera_profile_versions;
