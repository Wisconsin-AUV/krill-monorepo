-- name: GetVideoDepth :one
-- What depth needs to know about a video: the profile version its frames were
-- corrected with and the one its depth came from.
SELECT v.id, v.status, v.deleted_at, v.frame_count, v.camera_serial,
    v.camera_profile_version_id, v.depth_profile_version_id,
    dv.version AS depth_version
FROM videos v
LEFT JOIN camera_profile_versions dv ON dv.id = v.depth_profile_version_id
WHERE v.id = $1;

-- name: SetVideoDepth :execrows
-- Only while the video still has the frames the depth was computed from.
UPDATE videos SET depth_profile_version_id = @depth_profile_version_id
WHERE id = @id AND status = 'ready'
    AND camera_profile_version_id = @camera_profile_version_id;

-- name: ListVideoFrameIdx :many
SELECT id, idx FROM frames WHERE video_id = $1 ORDER BY idx;
