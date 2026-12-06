# Keypoint tracking on ZED footage

`zed.sh` scores keypoint tracking on three tracks of the gate's signs in the ZED recording `run_20261120_212622` (video `zed_212622`, SN 59343135, imported with the camera's default profile). It runs the tracking check from Admin > Keypoints in one process, with the same numbers, and splits them into boxes inside the camera's turns and elsewhere. `zed.json` holds the tracks.

**The keypoints on these tracks were placed by an agent, not a human.** They were read off zoomed frames with a pixel grid and are about ±5 px. Replace them as described under [Relabeling](#relabeling) before relying on small differences.

| Track | Label type | Frames | Posed boxes | Camera |
|---|---|---|---|---|
| `sos-turn` | `gate_sos` | 8846–8942 | 25, every 4th frame | turns at up to 49°/s over 8868–8889 while the sign moves about 450 px across the frame; 8 boxes in that turn |
| `hammer-near` | `gate_hammer` | 8967–8997 | 11, every 3rd frame | close enough that the sign is over half the frame's height, 33–36°/s at the start and 31–33°/s at 8980; its bottom right is out of frame on the first two boxes |
| `sos-crate` | `gate_sos` | 7972–8004 | 5, every 8th frame | under 23°/s, beside a crate |

Neither ZED recording shows a bin with a printed sheet, only empty crates, so there's no bin track.

The signs had no keypoints, so the scratch stack gave `gate_sos` and `gate_hammer` five: `sign_tl`, `sign_tr`, `sign_br`, `sign_bl` at the sheet's corners clockwise from its top left as printed, and `sign_center` at the intersection of the diagonals, as one quad without a reference design. A corner is where the sheet's straight edges meet, left unlabeled when it's out of frame, on the frame's edge, or hidden.

## Running

    FRAMES=<frames> CACHE=<cache> scripts/keypoints/zed.sh [--only TRACK] [--turn 30] [--pad 2] [--json out.json]

`FRAMES` holds the frames laid out as the bucket is. They are the import's corrected frames, which production's bucket doesn't have, so they're kept beside the database dump the tracks came from. `CACHE` holds SAM's masks. Use the saved one to compare with the baseline below: SAM's masks on the GPU depend on what else ran earlier in the process, and these tracks are sensitive to them. `hammer-near`'s median was 46 px in the in-app check, 70 px in `zed.sh` after `sos-turn`, and 55 px when tracked on its own, with masks no less than 0.997 IoU apart. Two runs in the same order gave identical masks.

A turn is any frame the camera turned at 30°/s or more (the IMU's gyro, averaged over the frame), with runs of them less than 3 frames apart merged and 2 frames added on each side.

## Baseline

Measured 2026-12-05 on the RX 6600 with `krill-worker:v0.10.0-rocm` and this branch's worker, SAM 2.1 small, no stored embeddings. Errors are in video pixels (1920×1080), for each box the farthest of its keypoints from the posed one. Kept is the posed boxes after each track's first that tracking placed keypoints on. Missed are posed keypoints tracking left unlabeled and extra are ones it placed where none was posed, centers aside.

The in-app tracking check, on the scratch stack:

| Type | Tracks | Frames | Kept | Median | 90th pct | Missed | Extra |
|---|---|---|---|---|---|---|---|
| `gate_sos` | 2 | 130 | 28/28 (100%) | 31 px | 42 px | 0 | 6 |
| `gate_hammer` | 1 | 31 | 10/10 (100%) | 46 px | 63 px | 9 | 0 |

| Type | Keypoint | Boxes | Median | 90th pct |
|---|---|---|---|---|
| `gate_sos` | sign_tl | 28 | 11 px | 22 px |
| | sign_tr | 28 | 8.5 px | 15 px |
| | sign_br | 24 | 31 px | 40 px |
| | sign_bl | 26 | 20 px | 38 px |
| | sign_center | 23 | 7.7 px | 16 px |
| `gate_hammer` | sign_tl | 10 | 36 px | 44 px |
| | sign_tr | 10 | 26 px | 37 px |
| | sign_bl | 10 | 43 px | 63 px |

Farthest off: `gate_sos` frames 8926 (80 frames tracked, 47 px), 8922 (76, 43 px), 8918 (72, 42 px), 8938 (92, 41 px), 8878 (32, 41 px); `gate_hammer` frames 8997 (30, 69 px), 8991 (24, 62 px), 8994 (27, 58 px), 8976 (9, 55 px), 8988 (21, 47 px). The admin page counts frames from 1, so it shows each one higher.

`zed.sh` with the saved masks:

| | Boxes | Kept | Median | 90th pct | Missed | Extra |
|---|---|---|---|---|---|---|
| all | 38 | 100% | 33.5 px | 75.3 px | 9 | 6 |
| turns | 11 | 100% | 27.6 px | 42.5 px | 2 | 1 |
| elsewhere | 27 | 100% | 35.4 px | 79.5 px | 7 | 5 |
| `sos-turn` | 24 | 100% | 31.5 px | 42.1 px | 0 | 5 |
| `hammer-near` | 10 | 100% | 70.2 px | 94.1 px | 9 | 0 |
| `sos-crate` | 4 | 100% | 20.9 px | 36.1 px | 0 | 1 |

| Keypoint | all | turns | elsewhere |
|---|---|---|---|
| sign_tl | 13.7 / 38.7 px | 18.2 / 38.3 px | 12.1 / 38.6 px |
| sign_tr | 11.2 / 67.7 px | 8.2 / 11.8 px | 12.9 / 79.5 px |
| sign_br | 30.8 / 39.6 px | 27.6 / 38.4 px | 31.1 / 39.1 px |
| sign_bl | 21.3 / 47.8 px | 20.4 / 36.7 px | 27.9 / 48.0 px |
| sign_center | 7.7 / 16.3 px | 6.4 / 8.8 px | 9.3 / 19.0 px |

Median / 90th percentile. `sos-turn` and `sos-crate` match the in-app check box for box. `hammer-near` doesn't, since its masks came out slightly different (see [Running](#running)).

What the numbers show:

- Tracking never dropped a sign. Every error is drift.
- The bottom corners drift most: 20–31 px median on `gate_sos` against 8.5–11 px for the top ones. On `sos-turn` the tracked bottom right sits 20–39 px above the posed one on almost every box from frame 8854 on, before the turn as well as through it, and the bottom left moves 20–46 px in toward the sheet's middle from 8874 on. The top left drifts 23–29 px during the turn (8878–8882) and comes back.
- `hammer-near` is the worst track, and its worst boxes are outside the turns. Its top right moves 50–85 px right and 35–60 px up from frame 8985 on, onto the rope the sign hangs from; its top left drifts 25–40 px left and down and its bottom left 30–60 px left. Its bottom right is never placed: it was out of frame on the first box, and tracking only carries keypoints the first box has, so it's missed on all 9 boxes where it shows.
- The turns aren't worse here, but there are only 11 boxes in them, 8 of them on one track.

## Checking the right eye

Track tasks on ZED videos with depth also track the object in the right eye, and every proposal records how the eyes compared: the IoU of the left eye's mask with the right eye's warped into the left by the depth, and how far apart the eyes put the keypoint they disagree on most, once the right eye's keypoints are moved into the left by the object's disparity. A proposal is flagged as drift, and the first frame of each stretch of them is queued for review, when the masks overlap less than 0.7 or the keypoints are more than 2.6% of the frame's width apart (50 px in 1920).

`zed.sh --stereo` measures this on the tracks here. `FRAMES` then also needs the right eye and the depth as the bucket has them: `right/`, `depth/`, `depth-mask/` and `depth.json` beside `frames/`. The scratch copies are in `~/krill-agents/SW-46/data` on the GPU box (`frames/` and `sam-cache/`, which holds both eyes' masks).

Measured 2026-12-06 with the same worker image and SAM 2.1 small, on the posed boxes after each track's first (38), against the agent's keypoints. Error is each box's farthest keypoint from the posed one:

| Track | Boxes | Error | Masks overlap | Keypoints apart |
|---|---|---|---|---|
| `hammer-near` 8970–8973 | 2 | 16–24 px | 0.80–0.82 | 22–28 px |
| `hammer-near` 8976–8997 | 8 | 42.5–99.5 px | 0.81–0.85 | 78–153 px |
| `sos-turn` | 24 | 14–47 px | 0.94–0.97 | 9–22 px |
| `sos-crate` | 4 | 10–38 px | 0.92–0.95 | 21–52 px (52 at 8004, 38 px off) |

How many boxes the keypoints flag, more than 50 px apart, for each meaning of a large error. The masks, under 0.7, flag none.

| Large error | Large boxes flagged | Other boxes flagged |
|---|---|---|
| 50 px or more | 7/7 | 2/31: `hammer-near` 8982 (42.5 px off) and `sos-crate` 8004 (38 px) |
| 40 px or more | 8/14 | 1/24: `sos-crate` 8004 |
| 30 px or more | 9/23 | 0/15 |

- The keypoint check catches drift onto something else: `hammer-near`'s top right sliding onto the rope from 8976 on. The left eye's flow follows the sign and its rope, while the right eye's, on frames with different glints and noise, doesn't slide the same way, so the eyes end up 78–153 px apart.
- It can't see `sos-turn`'s 30–47 px offsets. The bottom corners sit off in both eyes the same way from early on, so the eyes agree to 9–22 px. Only error the eyes don't share shows.
- The masks never flag here. Their overlap is 0.77–0.97 on every frame of the three tracks, and doesn't follow the keypoints' error. `hammer-near`'s is low throughout because the left eye's mask leaves out the hammer drawn on the sign and the right eye's doesn't. None of these tracks lost its sign, so the 0.7 cut, just under the lowest overlap seen, is untested against a box that really slid off.
- The 50 px cut sits between the most the eyes disagreed on a box within 30 px of the posed keypoints (32 px, `sos-crate` 7980) and the least on a box 60 px or more off (78 px, `hammer-near` 8976).

The same tracks tracked in the app on the scratch stack, as new tracks from each first posed box, flagged `hammer-near` on 20 of its 32 frames after the first, all from 8977 on, `sos-crate` from 8001 (4 of 32) and nothing on `sos-turn` up to 8942. SAM's masks there differ slightly from the harness's, so `hammer-near`'s keypoints were 46–76 px apart on its drifting frames rather than 78–153 px, and its box at 8976, 55 px off, wasn't flagged at 46 px apart.

## Relabeling

The data to restore the tracks is outside the repository, in `~/krill-agents/SW-38/data` on the GPU box: `sw38.sql.gz` (the scratch database trimmed to video 28's clips 347 and 351, the two label types, and tracks 754–756), `frames/` (both clips' corrected left-eye frames), `sam-cache/`, `zed.json` and `camera.json` from the import, and `restore.sh`.

To replace the agent's keypoints with a person's:

1. `~/krill-agents/SW-38/data/restore.sh <prefix> <postgres port> <minio port>`, then start an API and worker as it prints and sign in.
2. Open `zed_212622` clip 40 (tracks `gate_sos` 754 and `gate_hammer` 755) and clip 36 (`gate_sos` 756) in the labeling view. On each box posed on the frames in the table above, move each corner to where the sheet's edges meet, and clear the ones out of frame, on its edge, or hidden. Fix the box to the sheet if it's off.
3. Export them and rewrite `zed.json`:

        docker exec -i <prefix>-postgres psql -U krill -d krill -At -v tracks=754,755,756 \
            < scripts/keypoints/zed.sql > ~/labels/zed-labels.json
        LABELS=~/labels/zed-labels.json FRAMES=~/krill-agents/SW-38/data/frames \
            CACHE=~/krill-agents/SW-38/data/sam-cache scripts/keypoints/zed.sh --write /cache/zed.json
        cp ~/krill-agents/SW-38/data/sam-cache/zed.json scripts/keypoints/zed.json

4. Run the Tracking check on both types in Admin > Keypoints and `zed.sh` again, and replace the numbers above. A new first box asks SAM again, on the GPU.

For the in-app check in production, the signs need the same keypoints there: in Admin > Label types, give `gate_sos` and `gate_hammer` the five keypoints and the quad above.
