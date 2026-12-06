-- name: GetClip :one
SELECT c.* FROM clips c
JOIN videos v ON v.id = c.video_id
WHERE c.id = $1 AND c.deleted_at IS NULL AND v.deleted_at IS NULL;

-- name: GetClipLabelStats :one
SELECT
    (SELECT count(*) FROM frames f WHERE f.clip_id = $1 AND f.status <> 'unlabeled')::int AS labeled_frame_count,
    (SELECT count(*) FROM annotations a JOIN tracks t ON t.id = a.track_id WHERE t.clip_id = $1)::int AS box_count;

-- name: ListClipFrames :many
SELECT * FROM frames WHERE clip_id = $1 ORDER BY idx;

-- name: GetNeighbourClips :one
SELECT
    coalesce((
        SELECT p.id FROM clips p WHERE p.video_id = c.video_id AND p.idx = c.idx - 1 AND p.deleted_at IS NULL
    ), 0)::bigint AS previous_id,
    coalesce((
        SELECT n.id FROM clips n WHERE n.video_id = c.video_id AND n.idx = c.idx + 1 AND n.deleted_at IS NULL
    ), 0)::bigint AS next_id
FROM clips c
WHERE c.id = $1;

-- name: SetClipEmbedded :execrows
-- Does nothing when the clip's embeddings were deleted since @cleared_at,
-- read when the embed job started.
UPDATE clips SET embedded_at = now(), embeddings_used_at = now(), embed_model = @embed_model,
    embedding_bytes = sqlc.narg(embedding_bytes)
WHERE id = @id AND embeddings_cleared_at IS NOT DISTINCT FROM sqlc.narg(cleared_at)::timestamptz;

-- name: ClearClipEmbeddings :one
-- Includes clips in the trash, whose embeddings stay in storage too. With
-- @keep set, only a clip embedded with none of those models is cleared, and
-- with @used_before set, only one whose embeddings were last used before it.
UPDATE clips SET embedded_at = NULL, embed_model = '', embeddings_used_at = NULL, embedding_bytes = NULL,
    embeddings_cleared_at = now()
WHERE id = @id
    AND (sqlc.narg(keep)::text[] IS NULL OR (embedded_at IS NOT NULL AND embed_model <> ALL(sqlc.narg(keep)::text[])))
    AND (sqlc.narg(used_before)::timestamptz IS NULL OR embeddings_used_at < sqlc.narg(used_before))
RETURNING video_id, start_frame, frame_count;

-- name: ListUnusedClips :many
-- Embedded clips whose embeddings were last used before @used_before, least
-- recently used first, including those in the trash or in a trashed video.
SELECT id, video_id, start_frame, frame_count, embeddings_used_at
FROM clips
WHERE embedded_at IS NOT NULL AND embeddings_used_at < @used_before
ORDER BY embeddings_used_at, id;

-- name: ListUnmeasuredEmbeddedClips :many
SELECT id, video_id, start_frame, frame_count
FROM clips
WHERE embedded_at IS NOT NULL AND embedding_bytes IS NULL
ORDER BY id;

-- name: RecordClipEmbeddingBytes :exec
-- Leaves a clip alone that was cleared or embedded again while it was
-- measured.
UPDATE clips SET embedding_bytes = @embedding_bytes
WHERE id = @id AND embedded_at IS NOT NULL AND embedding_bytes IS NULL;

-- name: GetEmbeddingUsage :one
-- Includes clips in the trash, whose embeddings stay in storage too.
SELECT
    coalesce(sum(embedding_bytes), 0)::bigint AS bytes,
    count(*) AS clips,
    count(*) FILTER (WHERE embedding_bytes IS NULL) AS unmeasured
FROM clips
WHERE embedded_at IS NOT NULL;

-- name: ListOldModelClips :many
-- Clips embedded with none of the models in @keep, including those in the
-- trash or in a trashed video, whose embeddings stay in storage too.
SELECT id, video_id, start_frame, frame_count, embed_model
FROM clips
WHERE embedded_at IS NOT NULL AND embed_model <> ALL(@keep::text[])
ORDER BY video_id, start_frame;

-- name: MarkClipEmbeddingsUsed :execrows
-- Writes at most once an hour per clip, since every tracking click sends the
-- embeddings. The first use after embedding always counts, so a fresh
-- clip's first read shows.
UPDATE clips SET embeddings_used_at = now()
WHERE id = @id
    AND embedded_at IS NOT NULL
    AND (
        embeddings_used_at IS NULL
        OR embeddings_used_at <= embedded_at
        OR embeddings_used_at < now() - interval '1 hour'
    );

-- name: SubtractClipFrames :one
-- Locks the video row before touching its clips, so two clips trashed or
-- restored in one video renumber one after the other instead of
-- deadlocking.
UPDATE videos v SET frame_count = v.frame_count - c.frame_count
FROM clips c
WHERE c.id = $1 AND v.id = c.video_id AND c.deleted_at IS NULL AND v.deleted_at IS NULL
RETURNING v.id AS video_id;

-- name: AddClipFrames :one
UPDATE videos v SET frame_count = v.frame_count + c.frame_count
FROM clips c
WHERE c.id = $1 AND v.id = c.video_id AND c.deleted_at IS NOT NULL AND v.deleted_at IS NULL
RETURNING v.id AS video_id;

-- name: TrashClip :exec
UPDATE clips SET deleted_at = now(), deleted_by = sqlc.narg(user_id)::uuid WHERE id = @id;

-- name: RestoreClip :exec
-- Run after ParkClips. A live clip may hold the index the clip had, so it
-- comes back parked below the others until NumberClips.
UPDATE clips c SET deleted_at = NULL, deleted_by = NULL, idx = (
    SELECT least(min(l.idx), 0) - 1 FROM clips l WHERE l.video_id = c.video_id AND l.deleted_at IS NULL
)
WHERE c.id = $1;

-- name: ParkClips :exec
-- The unique index on (video_id, idx) is checked row by row, so renumbering
-- in one UPDATE can collide with a row that hasn't moved yet. Parking them
-- at negative indexes first avoids that.
UPDATE clips SET idx = -1 - idx WHERE video_id = $1 AND deleted_at IS NULL;

-- name: NumberClips :exec
-- Clips never overlap, so start_frame keeps a restored clip where it was.
UPDATE clips c SET idx = n.idx
FROM (
    SELECT l.id, (row_number() OVER (ORDER BY l.start_frame, l.id) - 1)::int AS idx
    FROM clips l
    WHERE l.video_id = $1 AND l.deleted_at IS NULL
) n
WHERE c.id = n.id;

-- name: ReleaseClipClaims :execrows
DELETE FROM clip_claims WHERE clip_id = ANY(@clip_ids::bigint[]);

-- name: DeleteClip :one
DELETE FROM clips WHERE id = $1 AND deleted_at IS NOT NULL
RETURNING video_id, start_frame, frame_count;

-- name: ListVideoClipIDs :many
SELECT id FROM clips WHERE video_id = $1 AND deleted_at IS NULL ORDER BY idx;
