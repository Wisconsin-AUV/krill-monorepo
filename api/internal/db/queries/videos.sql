-- name: CreateVideo :one
INSERT INTO videos (name, filename, extract_fps)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetVideo :one
SELECT * FROM videos WHERE id = $1 AND deleted_at IS NULL;

-- name: GetVideoInTrash :one
-- Also finds trashed videos, for ingest and the trash itself.
SELECT * FROM videos WHERE id = $1;

-- name: ListVideos :many
SELECT
    sqlc.embed(v),
    (SELECT count(*) FROM clips c WHERE c.video_id = v.id AND c.deleted_at IS NULL)::int AS clip_count,
    (
        SELECT count(*) FROM frames f JOIN clips c ON c.id = f.clip_id
        WHERE f.video_id = v.id AND c.deleted_at IS NULL AND f.status <> 'unlabeled'
    )::int AS labeled_frame_count,
    (
        SELECT count(*) FROM annotations a JOIN tracks t ON t.id = a.track_id JOIN clips c ON c.id = t.clip_id
        WHERE c.video_id = v.id AND c.deleted_at IS NULL
    )::int AS box_count,
    coalesce((
        SELECT c.start_frame + c.frame_count / 2 FROM clips c
        WHERE c.video_id = v.id AND c.deleted_at IS NULL
        ORDER BY c.idx
        OFFSET (SELECT count(*) / 2 FROM clips m WHERE m.video_id = v.id AND m.deleted_at IS NULL)
        LIMIT 1
    ), -1)::int AS thumbnail_frame
FROM videos v
WHERE v.deleted_at IS NULL
ORDER BY v.created_at DESC, v.id DESC;

-- name: CountClips :one
SELECT count(*)::int FROM clips WHERE video_id = $1 AND deleted_at IS NULL;

-- name: UpdateVideo :one
UPDATE videos SET
    name = coalesce(sqlc.narg('name'), name),
    notes = coalesce(sqlc.narg('notes'), notes),
    split = coalesce(sqlc.narg('split'), split),
    field_of_view = CASE WHEN sqlc.arg('set_field_of_view')::bool THEN sqlc.narg('field_of_view') ELSE field_of_view END
WHERE id = sqlc.arg('id') AND deleted_at IS NULL
RETURNING *;

-- name: TrashVideo :one
UPDATE videos SET deleted_at = now(), deleted_by = sqlc.narg(user_id)::uuid
WHERE id = @id AND deleted_at IS NULL
RETURNING *;

-- name: RestoreVideo :one
UPDATE videos SET deleted_at = NULL, deleted_by = NULL
WHERE id = $1 AND deleted_at IS NOT NULL
RETURNING *;

-- name: DeleteVideo :execrows
DELETE FROM videos WHERE id = $1;

-- name: QueueIngest :one
UPDATE videos SET status = 'queued', error = '', ingest_progress = 0
WHERE id = $1 AND status IN ('uploading', 'failed') AND recorrect_version_id IS NULL AND deleted_at IS NULL
RETURNING *;

-- name: QueueReextract :one
UPDATE videos SET status = 'queued', error = '', ingest_progress = 0, extract_fps = @extract_fps
WHERE id = @id AND status IN ('ready', 'failed') AND recorrect_version_id IS NULL AND deleted_at IS NULL
RETURNING *;

-- name: StartProcessing :execrows
UPDATE videos SET status = 'processing', error = '', ingest_progress = 0, depth_profile_version_id = NULL
WHERE id = $1;

-- name: SetVideoProbe :exec
UPDATE videos SET width = $2, height = $3, fps = $4, duration_ms = $5,
    camera_serial = sqlc.narg(camera_serial),
    camera_profile_version_id = sqlc.narg(camera_profile_version_id)
WHERE id = $1;

-- name: SetIngestProgress :exec
UPDATE videos SET ingest_progress = $2 WHERE id = $1;

-- name: FinishIngest :exec
UPDATE videos SET status = 'ready', ingest_progress = 1, frame_count = $2
WHERE id = $1;

-- name: FailInterruptedIngests :execrows
UPDATE videos SET status = 'failed', error = 'Ingest was interrupted by an API restart.'
WHERE status = 'processing' AND recorrect_version_id IS NULL;

-- name: FailIngest :exec
UPDATE videos SET status = 'failed', error = $2 WHERE id = $1;

-- name: DeleteClips :exec
DELETE FROM clips WHERE video_id = $1;

-- name: CreateClip :one
INSERT INTO clips (video_id, idx, start_frame, frame_count)
VALUES ($1, $2, $3, $4)
RETURNING id;

-- name: ListClips :many
SELECT
    sqlc.embed(c),
    (SELECT count(*) FROM frames f WHERE f.clip_id = c.id AND f.status <> 'unlabeled')::int AS labeled_frame_count,
    (SELECT count(*) FROM annotations a JOIN tracks t ON t.id = a.track_id WHERE t.clip_id = c.id)::int AS box_count
FROM clips c
WHERE c.video_id = $1 AND c.deleted_at IS NULL
ORDER BY c.idx;

-- name: GetVideoLabelStats :one
SELECT
    (
        SELECT count(*) FROM frames f JOIN clips c ON c.id = f.clip_id
        WHERE f.video_id = $1 AND c.deleted_at IS NULL AND f.status <> 'unlabeled'
    )::int AS labeled_frame_count,
    (
        SELECT count(*) FROM annotations a JOIN tracks t ON t.id = a.track_id JOIN clips c ON c.id = t.clip_id
        WHERE c.video_id = $1 AND c.deleted_at IS NULL
    )::int AS box_count,
    coalesce((
        SELECT c.start_frame + c.frame_count / 2 FROM clips c
        WHERE c.video_id = $1 AND c.deleted_at IS NULL
        ORDER BY c.idx
        OFFSET (SELECT count(*) / 2 FROM clips m WHERE m.video_id = $1 AND m.deleted_at IS NULL)
        LIMIT 1
    ), -1)::int AS thumbnail_frame;

-- name: InsertFrames :copyfrom
INSERT INTO frames (video_id, clip_id, idx, phash, timestamp_ns, angular_rate, blurry) VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListVideosWithoutAngularRates :many
-- Videos whose frames have capture times but no gyro rates, because they were
-- imported before rates were measured.
SELECT v.id FROM videos v
WHERE v.status = 'ready' AND v.camera_serial IS NOT NULL
    AND EXISTS (SELECT 1 FROM frames f WHERE f.video_id = v.id AND f.timestamp_ns IS NOT NULL)
    AND NOT EXISTS (SELECT 1 FROM frames f WHERE f.video_id = v.id AND f.angular_rate IS NOT NULL)
ORDER BY v.id;

-- name: ListFrameTimestamps :many
SELECT id, timestamp_ns::bigint AS timestamp_ns FROM frames
WHERE video_id = $1 AND timestamp_ns IS NOT NULL
ORDER BY idx;

-- name: SetAngularRates :exec
UPDATE frames f SET angular_rate = u.rate, blurry = u.rate > sqlc.arg('blurry_rate')::real
FROM (SELECT unnest(sqlc.arg('ids')::bigint[]) AS id, unnest(sqlc.arg('rates')::real[]) AS rate) u
WHERE f.id = u.id;

-- name: FlagBlurryFrames :execrows
-- Brings every frame's flag in line with the current threshold.
UPDATE frames SET blurry = angular_rate > sqlc.arg('blurry_rate')::real
WHERE angular_rate IS NOT NULL AND blurry <> (angular_rate > sqlc.arg('blurry_rate')::real);
