-- +goose Up
-- Each box of a rectified stereo video's left eye as the GPU worker found it
-- in the right eye, kept so exports don't look for it again. A box that has
-- moved, or a video corrected with another profile since, is looked for
-- again, so the left box and the profile it was found with are kept too.
CREATE TABLE right_eye_boxes (
    annotation_id bigint PRIMARY KEY REFERENCES annotations (id) ON DELETE CASCADE,
    camera_profile_version_id bigint NOT NULL REFERENCES camera_profile_versions (id) ON DELETE CASCADE,
    left_x double precision NOT NULL,
    left_y double precision NOT NULL,
    left_width double precision NOT NULL,
    left_height double precision NOT NULL,
    left_corners double precision[],
    left_keypoints double precision[],
    -- Null when the box wasn't found in the right eye, which dropped says
    -- why.
    x double precision,
    y double precision,
    width double precision,
    height double precision,
    corners double precision[],
    keypoints double precision[],
    dropped text NOT NULL DEFAULT '',
    -- How far left the object sits in the right eye, in pixels.
    disparity real NOT NULL DEFAULT 0,
    model text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((x IS NULL) = (dropped <> ''))
);

-- +goose Down
DROP TABLE right_eye_boxes;
