-- The boxes posed by hand on the tracks zed.json names, for zed.py --labels.
-- Run with psql -At -v tracks=754,755,756.
SELECT coalesce(json_object_agg(track_id, boxes), '{}')
FROM (
    SELECT a.track_id, json_agg(json_build_object(
        'idx', f.idx,
        'box', json_build_array(a.x, a.y, a.width, a.height),
        'keypoints', a.keypoints
    ) ORDER BY f.idx) AS boxes
    FROM annotations a
    JOIN frames f ON f.id = a.frame_id
    WHERE a.track_id = ANY (string_to_array(:'tracks', ',')::bigint[])
        AND a.source = 'human' AND a.keypoints IS NOT NULL
    GROUP BY a.track_id
) t;
