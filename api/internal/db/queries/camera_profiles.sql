-- name: ListCameraProfiles :many
-- Each serial's latest version.
SELECT DISTINCT ON (p.serial) p.*, u.name AS created_by_name,
    (SELECT count(*) FROM videos v
     JOIN camera_profile_versions pv ON pv.id = v.camera_profile_version_id
     WHERE pv.serial = p.serial AND v.deleted_at IS NULL)::int AS video_count
FROM camera_profile_versions p
LEFT JOIN users u ON u.id = p.created_by
ORDER BY p.serial, p.version DESC;

-- name: GetCameraProfile :one
-- The serial's latest version.
SELECT * FROM camera_profile_versions WHERE serial = $1 ORDER BY version DESC LIMIT 1;

-- name: CountCameraProfileVideos :one
-- Videos not in the trash corrected with any of the serial's versions.
SELECT count(*)::int FROM videos v
JOIN camera_profile_versions pv ON pv.id = v.camera_profile_version_id
WHERE pv.serial = $1 AND v.deleted_at IS NULL;

-- name: GetCameraProfileVersion :one
SELECT * FROM camera_profile_versions WHERE id = $1;

-- name: CreateCameraProfileVersion :one
-- Concurrent saves of one serial collide on the unique version instead of
-- both winning.
INSERT INTO camera_profile_versions (
    serial, version, conf, conf_filename, rectify, snell, refractive_index,
    water_focal_length, center_x, center_y, housing_mask, created_by
) VALUES (
    @serial,
    coalesce((SELECT max(version) FROM camera_profile_versions WHERE serial = @serial), 0) + 1,
    @conf, @conf_filename, @rectify, @snell, @refractive_index,
    @water_focal_length, sqlc.narg(center_x), sqlc.narg(center_y), sqlc.narg(housing_mask), sqlc.narg(created_by)
)
RETURNING *;
