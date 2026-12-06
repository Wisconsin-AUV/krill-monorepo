-- name: CreateDataset :one
INSERT INTO datasets (name, options, stats) VALUES ($1, $2, $3) RETURNING *;

-- name: GetDataset :one
SELECT * FROM datasets WHERE id = $1;

-- name: ListDatasets :many
SELECT * FROM datasets ORDER BY created_at DESC, id DESC;

-- name: DeleteDataset :execrows
DELETE FROM datasets WHERE id = $1;

-- name: StartDataset :execrows
UPDATE datasets SET status = 'running', error = '', progress = 0 WHERE id = $1;

-- name: SetDatasetProgress :exec
UPDATE datasets SET progress = $2 WHERE id = $1;

-- name: SetDatasetStats :exec
UPDATE datasets SET stats = $2 WHERE id = $1;

-- name: FinishDataset :exec
UPDATE datasets SET status = 'ready', progress = 1, size_bytes = $2, finished_at = now() WHERE id = $1;

-- name: FailDataset :exec
UPDATE datasets SET status = 'failed', error = $2, finished_at = now() WHERE id = $1;

-- name: FailInterruptedDatasets :execrows
UPDATE datasets SET status = 'failed', error = 'Export was interrupted by an API restart.', finished_at = now()
WHERE status = 'running';

-- name: ListExportVideos :many
-- A video is stereo when its profile rectified both eyes, so a point lies on
-- the same row of each.
SELECT v.id, v.name, v.split, v.field_of_view, v.camera_profile_version_id, coalesce(p.rectify, false)::bool AS stereo
FROM videos v
LEFT JOIN camera_profile_versions p ON p.id = v.camera_profile_version_id
WHERE v.status = 'ready'
    AND v.deleted_at IS NULL
    AND (cardinality(sqlc.arg('video_ids')::bigint[]) = 0 OR v.id = ANY(sqlc.arg('video_ids')::bigint[]))
ORDER BY v.id;

-- name: ListExportFrames :many
SELECT f.id, f.video_id, f.clip_id, f.idx, f.phash, f.status, f.blurry
FROM frames f
JOIN live_clips c ON c.id = f.clip_id
JOIN videos v ON v.id = f.video_id
WHERE v.status = 'ready'
    AND (cardinality(sqlc.arg('video_ids')::bigint[]) = 0 OR v.id = ANY(sqlc.arg('video_ids')::bigint[]))
ORDER BY f.video_id, f.idx;

-- name: ListExportFrameTimes :many
-- When each of ListExportFrames' frames was captured, for cameras that
-- record it.
SELECT f.id, f.video_id, f.timestamp_ns::bigint AS timestamp_ns
FROM frames f
JOIN live_clips c ON c.id = f.clip_id
JOIN videos v ON v.id = f.video_id
WHERE v.status = 'ready'
    AND f.timestamp_ns IS NOT NULL
    AND (cardinality(sqlc.arg('video_ids')::bigint[]) = 0 OR v.id = ANY(sqlc.arg('video_ids')::bigint[]))
ORDER BY f.video_id, f.idx;

-- name: ListExportAnnotations :many
-- A tracked object whose last box is still a proposal may have drifted, so
-- none of its boxes count until someone confirms that last frame. Pre-labels
-- are found on each frame on their own, so they can't drift.
WITH last_boxes AS (
    SELECT DISTINCT ON (a.track_id) a.track_id, a.status, a.source
    FROM annotations a
    JOIN frames f ON f.id = a.frame_id
    WHERE a.status <> 'rejected'
    ORDER BY a.track_id, f.idx DESC
)
SELECT a.id, a.frame_id, a.x, a.y, a.width, a.height, a.corners, a.keypoints, a.status, t.label_type_id, t.attributes,
    (l.status = 'proposed' AND l.source = 'sam')::bool AS track_unconfirmed
FROM annotations a
JOIN tracks t ON t.id = a.track_id
JOIN last_boxes l ON l.track_id = a.track_id
JOIN frames f ON f.id = a.frame_id
JOIN live_clips c ON c.id = f.clip_id
JOIN videos v ON v.id = f.video_id
WHERE v.status = 'ready'
    AND f.status <> 'unlabeled'
    AND a.status <> 'rejected'
    AND (cardinality(sqlc.arg('video_ids')::bigint[]) = 0 OR v.id = ANY(sqlc.arg('video_ids')::bigint[]))
ORDER BY a.frame_id, a.track_id;

-- name: ListAllLabelTypes :many
SELECT * FROM label_types ORDER BY position, id;

-- name: ListRightEyeBoxes :many
-- Right-eye boxes found from each box as it is now, on the frames its video's
-- profile corrected.
SELECT r.annotation_id, r.x, r.y, r.width, r.height, r.corners, r.keypoints, r.dropped
FROM right_eye_boxes r
JOIN annotations a ON a.id = r.annotation_id
JOIN frames f ON f.id = a.frame_id
JOIN videos v ON v.id = f.video_id
WHERE v.camera_profile_version_id = r.camera_profile_version_id
    AND (cardinality(sqlc.arg('video_ids')::bigint[]) = 0 OR v.id = ANY(sqlc.arg('video_ids')::bigint[]))
    AND r.left_x = a.x AND r.left_y = a.y AND r.left_width = a.width AND r.left_height = a.height
    AND r.left_corners IS NOT DISTINCT FROM a.corners
    AND r.left_keypoints IS NOT DISTINCT FROM a.keypoints;

-- name: SaveRightEyeBox :exec
-- Boxes deleted while the worker looked for them are skipped.
INSERT INTO right_eye_boxes (
    annotation_id, camera_profile_version_id,
    left_x, left_y, left_width, left_height, left_corners, left_keypoints,
    x, y, width, height, corners, keypoints, dropped, disparity, model
)
SELECT a.id, @camera_profile_version_id,
    @left_x, @left_y, @left_width, @left_height, @left_corners, @left_keypoints,
    @x, @y, @width, @height, @corners, @keypoints, @dropped, @disparity, @model
FROM annotations a WHERE a.id = @annotation_id
ON CONFLICT (annotation_id) DO UPDATE SET
    camera_profile_version_id = excluded.camera_profile_version_id,
    left_x = excluded.left_x, left_y = excluded.left_y,
    left_width = excluded.left_width, left_height = excluded.left_height,
    left_corners = excluded.left_corners, left_keypoints = excluded.left_keypoints,
    x = excluded.x, y = excluded.y, width = excluded.width, height = excluded.height,
    corners = excluded.corners, keypoints = excluded.keypoints,
    dropped = excluded.dropped, disparity = excluded.disparity, model = excluded.model,
    created_at = now();
