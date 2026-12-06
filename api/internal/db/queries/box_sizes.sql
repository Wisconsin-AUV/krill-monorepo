-- name: ListSizeCheckBoxes :many
-- The boxes on a video's done frames, or on @frame_ids of them, whose type
-- has a size to check them against. A frame already reviewed for size since
-- its boxes last changed is left out, so a reviewer who accepted it isn't
-- asked again.
SELECT a.id, a.frame_id, f.idx AS frame_idx, a.x, a.y, a.width, a.height, a.corners,
    lt.name AS label_type, lt.size, lt.size_min, lt.size_max
FROM annotations a
JOIN frames f ON f.id = a.frame_id
JOIN live_clips c ON c.id = f.clip_id
JOIN tracks t ON t.id = a.track_id
JOIN label_types lt ON lt.id = t.label_type_id
WHERE f.video_id = @video_id
    AND (sqlc.narg(frame_ids)::bigint[] IS NULL OR f.id = ANY (sqlc.narg(frame_ids)::bigint[]))
    AND f.status = 'labeled'
    AND a.status = 'verified'
    AND (lt.size IS NOT NULL OR lt.size_min IS NOT NULL OR lt.size_max IS NOT NULL)
    AND NOT EXISTS (
        SELECT 1 FROM reviews r
        WHERE r.frame_id = f.id AND r.reason = 'size'
            AND r.created_at >= (SELECT max(b.updated_at) FROM annotations b WHERE b.frame_id = f.id)
    )
ORDER BY f.idx, a.id;

-- name: ListSizeCheckVideos :many
-- Videos with depth that have done frames with a box of the label type.
SELECT DISTINCT f.video_id
FROM annotations a
JOIN tracks t ON t.id = a.track_id
JOIN frames f ON f.id = a.frame_id
JOIN live_clips c ON c.id = f.clip_id
JOIN videos v ON v.id = f.video_id
WHERE t.label_type_id = $1 AND f.status = 'labeled' AND v.depth_profile_version_id IS NOT NULL
ORDER BY f.video_id;
