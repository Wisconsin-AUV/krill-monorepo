-- +goose Up
-- How a proposal tracked in a ZED video with depth compared with tracking the
-- same object in the right eye: the IoU of the two eyes' masks, and how far
-- apart the eyes put the keypoint they disagree on most, as a share of the
-- frame's width. Null when not compared.
ALTER TABLE annotations
    ADD COLUMN eye_masks real,
    ADD COLUMN eye_keypoints real;

-- +goose Down
ALTER TABLE annotations
    DROP COLUMN eye_keypoints,
    DROP COLUMN eye_masks;
