-- name: ListRecorrectStats :many
-- What re-correcting each video moves, and who is labeling it. Labels in
-- the trash move too, so a restored clip still lines up with its frames.
SELECT
    v.id, v.name, v.status, v.width, v.height, v.camera_serial, v.recorrect_version_id, v.recorrect_replaced,
    coalesce(cur.version, 0)::int AS current_version,
    (SELECT count(*) FROM annotations a JOIN frames f ON f.id = a.frame_id WHERE f.video_id = v.id)::int AS box_count,
    (
        SELECT count(*) FROM annotations a JOIN frames f ON f.id = a.frame_id
        WHERE f.video_id = v.id AND a.keypoints IS NOT NULL
    )::int AS keypoint_box_count,
    (SELECT count(*) FROM gold_frames g JOIN frames f ON f.id = g.frame_id WHERE f.video_id = v.id)::int AS gold_frame_count,
    coalesce((
        SELECT string_agg(DISTINCT u.name, ', ')
        FROM clip_claims cc
        JOIN clips c ON c.id = cc.clip_id
        JOIN users u ON u.id = cc.user_id
        WHERE c.video_id = v.id AND cc.active_at >= @active_since
    ), '')::text AS labelers
FROM videos v
LEFT JOIN camera_profile_versions cur ON cur.id = v.camera_profile_version_id
WHERE v.id = ANY(@ids::bigint[]) AND v.deleted_at IS NULL
ORDER BY v.id;

-- name: ListVideoTrackIDs :many
SELECT t.id FROM tracks t JOIN clips c ON c.id = t.clip_id WHERE c.video_id = $1;

-- name: ListAllVideoClipIDs :many
-- Every clip of the video, trashed ones too.
SELECT id FROM clips WHERE video_id = $1 ORDER BY idx;

-- name: ListVideoTrialIDs :many
SELECT mt.id FROM model_trials mt JOIN clips c ON c.id = mt.clip_id WHERE c.video_id = $1;

-- name: QueueRecorrect :one
-- A video whose last re-correction stopped partway may be re-corrected again
-- to finish it.
UPDATE videos SET status = 'queued', error = '', ingest_progress = 0, recorrect_version_id = @version_id::bigint
WHERE id = @id AND deleted_at IS NULL
    AND ((status = 'ready' AND recorrect_version_id IS NULL) OR (status = 'failed' AND recorrect_replaced))
RETURNING *;

-- RequeueRecorrect readies a video whose re-correction stopped partway for
-- its job to run again.
-- name: RequeueRecorrect :execrows
UPDATE videos SET status = 'queued', error = '', ingest_progress = 0
WHERE id = @id AND status = 'failed' AND recorrect_replaced AND recorrect_version_id = @version_id::bigint;

-- name: StartRecorrect :execrows
UPDATE videos SET status = 'processing', error = '', ingest_progress = 0
WHERE id = @id AND status = 'queued' AND recorrect_version_id = @version_id::bigint;

-- name: MarkRecorrectReplacing :exec
UPDATE videos SET recorrect_replaced = true WHERE id = $1;

-- name: LockRecorrectingVideo :one
SELECT * FROM videos
WHERE id = @id AND status = 'processing' AND recorrect_version_id = @version_id::bigint
FOR UPDATE;

-- name: ListVideoFrameTimes :many
-- Trashed clips' frames too, which re-correcting replaces like the rest.
SELECT idx, timestamp_ns FROM frames WHERE video_id = $1 ORDER BY idx;

-- name: SetFramePhashes :exec
UPDATE frames f SET phash = u.phash
FROM (SELECT unnest(@idxs::int[]) AS idx, unnest(@phashes::bigint[]) AS phash) u
WHERE f.video_id = @video_id AND f.idx = u.idx;

-- name: ClearVideoEmbeddings :exec
UPDATE clips SET embedded_at = NULL, embed_model = '' WHERE video_id = $1;

-- name: FinishRecorrect :exec
UPDATE videos SET status = 'ready', error = '', ingest_progress = 1,
    camera_profile_version_id = recorrect_version_id, recorrect_version_id = NULL, recorrect_replaced = false
WHERE id = $1;

-- name: StopRecorrect :exec
-- Puts a video whose re-correction stopped before it replaced a frame back
-- as it was, with @error saying why. One that stopped after fails with
-- @partial_error, and stays out of labeling until it is re-corrected again.
UPDATE videos SET
    status = CASE WHEN recorrect_replaced THEN 'failed' ELSE 'ready' END,
    error = CASE WHEN recorrect_replaced THEN @partial_error::text ELSE @error::text END,
    ingest_progress = CASE WHEN recorrect_replaced THEN ingest_progress ELSE 1 END,
    recorrect_version_id = CASE WHEN recorrect_replaced THEN recorrect_version_id END
WHERE id = @id AND recorrect_version_id IS NOT NULL;

-- name: StopInterruptedRecorrections :execrows
UPDATE videos SET
    status = CASE WHEN recorrect_replaced THEN 'failed' ELSE 'ready' END,
    error = CASE WHEN recorrect_replaced
        THEN 'Re-correcting was interrupted by an API restart after replacing some of its frames. Re-correct it again to finish.'
        ELSE 'Re-correcting was interrupted by an API restart.' END,
    ingest_progress = CASE WHEN recorrect_replaced THEN ingest_progress ELSE 1 END,
    recorrect_version_id = CASE WHEN recorrect_replaced THEN recorrect_version_id END
WHERE status = 'processing' AND recorrect_version_id IS NOT NULL;

-- name: ListAnnotationsToMove :many
SELECT a.id, a.track_id, a.x, a.y, a.width, a.height, a.corners, a.keypoints, t.label_type_id
FROM annotations a
JOIN frames f ON f.id = a.frame_id
JOIN tracks t ON t.id = a.track_id
WHERE f.video_id = $1
ORDER BY a.id
FOR UPDATE OF a;

-- name: MoveAnnotation :exec
UPDATE annotations SET x = @x, y = @y, width = @width, height = @height,
    corners = sqlc.narg(corners)::double precision[], keypoints = sqlc.narg(keypoints)::double precision[]
WHERE id = @id;

-- name: DeleteAnnotationByID :exec
DELETE FROM annotations WHERE id = $1;

-- name: ListGoldFramesToMove :many
SELECT g.frame_id, g.boxes FROM gold_frames g JOIN frames f ON f.id = g.frame_id
WHERE f.video_id = $1
ORDER BY g.frame_id
FOR UPDATE OF g;

-- name: SetGoldFrameBoxes :exec
UPDATE gold_frames SET boxes = @boxes WHERE frame_id = @frame_id;

-- name: ListGoldAttemptsToMove :many
SELECT g.frame_id, g.user_id, g.boxes FROM gold_attempts g JOIN frames f ON f.id = g.frame_id
WHERE f.video_id = $1
ORDER BY g.frame_id, g.user_id
FOR UPDATE OF g;

-- name: SetGoldAttemptBoxes :exec
UPDATE gold_attempts SET boxes = @boxes WHERE frame_id = @frame_id AND user_id = @user_id;

-- name: ListRejectedPrelabelsToMove :many
SELECT r.id, r.x, r.y, r.width, r.height FROM rejected_prelabels r JOIN frames f ON f.id = r.frame_id
WHERE f.video_id = $1
ORDER BY r.id
FOR UPDATE OF r;

-- name: MoveRejectedPrelabel :exec
UPDATE rejected_prelabels SET x = @x, y = @y, width = @width, height = @height WHERE id = @id;

-- name: DeleteRejectedPrelabel :exec
DELETE FROM rejected_prelabels WHERE id = $1;

-- name: ListTrialBoxesToMove :many
SELECT b.id, b.x, b.y, b.width, b.height, b.corners, b.keypoints FROM model_trial_boxes b
JOIN frames f ON f.id = b.frame_id
WHERE f.video_id = $1
ORDER BY b.id
FOR UPDATE OF b;

-- name: MoveTrialBox :exec
UPDATE model_trial_boxes SET x = @x, y = @y, width = @width, height = @height,
    corners = sqlc.narg(corners)::double precision[], keypoints = sqlc.narg(keypoints)::double precision[]
WHERE id = @id;

-- name: DeleteTrialBox :exec
DELETE FROM model_trial_boxes WHERE id = $1;
