-- name: ListFramesFrom :many
SELECT * FROM frames WHERE clip_id = $1 AND idx >= $2 ORDER BY idx;

-- name: ListVerifiedKeypoints :many
-- Keypoints on blurry frames are left out, since a smeared frame is a poor
-- place for tracking to restart from.
SELECT a.frame_id, f.idx, a.keypoints FROM annotations a
JOIN frames f ON f.id = a.frame_id
WHERE a.track_id = $1 AND a.status = 'verified' AND a.keypoints IS NOT NULL AND NOT f.blurry
ORDER BY f.idx;

-- name: DeleteTrackProposalsFrom :exec
-- Clears what an earlier run proposed on frames the new run covers.
DELETE FROM annotations a
USING frames f
WHERE f.id = a.frame_id
    AND a.track_id = sqlc.arg('track_id')
    AND a.status = 'proposed'
    AND f.idx >= sqlc.arg('from_idx');

-- name: UpsertProposals :execrows
-- Only proposals are replaced. Boxes a labeler drew, accepted, or rejected stay.
-- @corners holds eight values per box, which are ignored unless the box's
-- @has_corners is set. @keypoints holds each box's keypoints one after
-- another, with box i's ending at @keypoint_ends[i], and a box with none
-- gets NULL. @eye_masks and @eye_keypoints hold how the eyes compared on each
-- box, negative where they weren't.
INSERT INTO annotations (track_id, frame_id, x, y, width, height, corners, keypoints, source, status, model_version, eye_masks, eye_keypoints)
SELECT
    sqlc.arg('track_id'),
    (sqlc.arg('frame_ids')::bigint[])[i],
    (sqlc.arg('xs')::float8[])[i],
    (sqlc.arg('ys')::float8[])[i],
    (sqlc.arg('widths')::float8[])[i],
    (sqlc.arg('heights')::float8[])[i],
    CASE WHEN (sqlc.arg('has_corners')::bool[])[i] THEN (sqlc.arg('corners')::float8[])[(i - 1) * 8 + 1:i * 8] END,
    CASE WHEN (sqlc.arg('keypoint_ends')::int[])[i] > coalesce((sqlc.arg('keypoint_ends')::int[])[i - 1], 0)
        THEN (sqlc.arg('keypoints')::float8[])[coalesce((sqlc.arg('keypoint_ends')::int[])[i - 1], 0) + 1:(sqlc.arg('keypoint_ends')::int[])[i]]
    END,
    sqlc.arg('source'),
    'proposed',
    sqlc.arg('model_version'),
    nullif(greatest((sqlc.arg('eye_masks')::float4[])[i], -1), -1),
    nullif(greatest((sqlc.arg('eye_keypoints')::float4[])[i], -1), -1)
FROM generate_subscripts(sqlc.arg('frame_ids')::bigint[], 1) AS i
ON CONFLICT (track_id, frame_id) DO UPDATE SET
    x = excluded.x,
    y = excluded.y,
    width = excluded.width,
    height = excluded.height,
    corners = excluded.corners,
    keypoints = excluded.keypoints,
    source = excluded.source,
    model_version = excluded.model_version,
    eye_masks = excluded.eye_masks,
    eye_keypoints = excluded.eye_keypoints,
    updated_at = now()
WHERE annotations.status = 'proposed';

-- name: ListTrackBoxes :many
SELECT a.id, a.frame_id, a.x, a.y, a.width, a.height, a.keypoints, a.status, a.drift, a.eye_masks, a.eye_keypoints, v.width AS frame_width, v.height AS frame_height
FROM annotations a
JOIN frames f ON f.id = a.frame_id
JOIN videos v ON v.id = f.video_id
WHERE a.track_id = $1
ORDER BY f.idx;

-- name: SetDrift :exec
UPDATE annotations SET
    drift = CASE WHEN id = ANY(sqlc.arg('flagged_ids')::bigint[]) THEN 'flagged' ELSE 'ok' END
WHERE id = ANY(sqlc.arg('ids')::bigint[]) AND status = 'proposed';

-- name: DeleteTrackIfEmpty :execrows
DELETE FROM tracks t
WHERE t.id = $1 AND NOT EXISTS (SELECT 1 FROM annotations a WHERE a.track_id = t.id);

-- name: AcceptFrameProposals :exec
UPDATE annotations SET
    status = 'verified',
    drift = CASE WHEN drift = 'flagged' THEN 'reviewed' ELSE drift END,
    updated_by = sqlc.arg('user_id')::uuid,
    updated_at = now()
WHERE frame_id = sqlc.arg('frame_id') AND status = 'proposed';

-- name: GetTrackBox :one
SELECT x, y, width, height, keypoints FROM annotations
WHERE track_id = $1 AND frame_id = $2 AND status <> 'rejected';

-- name: LockTrackAnnotation :one
SELECT id, keypoints, status FROM annotations
WHERE track_id = $1 AND frame_id = $2
FOR UPDATE;

-- name: ProposeKeypoints :exec
-- The box stays where it is, but someone has to check its keypoints.
UPDATE annotations SET
    keypoints = @keypoints,
    status = 'proposed',
    source = 'sam',
    model_version = @model_version,
    updated_at = now()
WHERE id = @id;

-- name: ListFrameBoxes :many
SELECT x, y, width, height FROM annotations
WHERE frame_id = $1 AND status <> 'rejected';

-- name: SetFittedCorners :execrows
-- Boxes anyone changed since the fit listed them, which @updated_ats records,
-- are left alone, as are boxes moved to another type. @corners holds eight
-- values per box.
UPDATE annotations a SET
    x = (@xs::float8[])[i],
    y = (@ys::float8[])[i],
    width = (@widths::float8[])[i],
    height = (@heights::float8[])[i],
    corners = (@corners::float8[])[(i - 1) * 8 + 1:i * 8]
FROM generate_subscripts(@ids::bigint[], 1) AS i, tracks t, label_types lt
WHERE a.id = (@ids::bigint[])[i]
    AND a.updated_at = (@updated_ats::timestamptz[])[i]
    AND a.corners IS NULL
    AND t.id = a.track_id AND lt.id = t.label_type_id
    AND lt.id = @label_type_id AND lt.oriented;

-- name: SetFittedKeypoints :execrows
-- Like SetFittedCorners, and also leaves boxes someone labeled keypoints on.
-- @keypoints holds each box's keypoints one after another, with box i's
-- ending at @keypoint_ends[i].
UPDATE annotations a SET
    keypoints = (@keypoints::float8[])[coalesce((@keypoint_ends::int[])[i - 1], 0) + 1:(@keypoint_ends::int[])[i]],
    status = 'proposed',
    updated_at = now()
FROM generate_subscripts(@ids::bigint[], 1) AS i, tracks t, label_types lt
WHERE a.id = (@ids::bigint[])[i]
    AND a.updated_at = (@updated_ats::timestamptz[])[i]
    AND a.keypoints IS NULL
    AND a.status <> 'rejected'
    AND t.id = a.track_id AND lt.id = t.label_type_id
    AND lt.id = @label_type_id AND lt.keypoints <> '[]';
