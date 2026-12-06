-- +goose Up
-- A PNG of a raw side-by-side frame, nonzero where the camera's housing covers
-- the view, so depth there is marked invalid. Null when the housing never
-- shows.
ALTER TABLE camera_profile_versions ADD COLUMN housing_mask bytea;

-- The camera profile version a video's stored depth was computed with. Null
-- until it has depth. Depth from an older version than the camera's latest
-- is stale.
ALTER TABLE videos ADD COLUMN depth_profile_version_id bigint REFERENCES camera_profile_versions (id);

-- +goose Down
ALTER TABLE videos DROP COLUMN depth_profile_version_id;
ALTER TABLE camera_profile_versions DROP COLUMN housing_mask;
