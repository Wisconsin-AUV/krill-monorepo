# Spike: tracking a sheet in 3D from the ZED's two eyes

The question was whether a sheet's corners tracked as one rigid rectangle in 3D, using the ZED's right eye for depth, drift less than the 2D keypoint tracker. The prototype is `stereo.py`, run through `stereo.sh`. It's a script, not worker code.

**The ground-truth keypoints are the ones an agent placed for `zed.sh`, not a person's** (about ±5 px). They are on the gate's two signs, not on crates. These recordings have no bins with sheets, and their crates are empty and seen from the side (see Limits).

## Method

The tracks, frames, SAM masks and 2D results are `zed.sh`'s: the three tracks in `zed.json` on `zed_212622`, and the saved baseline of the 2D tracker (`zed.sh --json`). Each track starts from its first posed box, as in `zed.sh`.

1. **Depth on the first box.** Each corner is lifted to 3D using the disparity of a plane. The plane is fitted to features inside the sheet, each matched along its row in the corrected right eye with normalized correlation and a sub-pixel parabola. Sheet planes fit their features to a median of 0.12–0.44 px.
2. **Size.** The rectangle's width and height are measured from those corners (`--size first`). A fixed size can be passed instead.
3. **Each frame**, the pose is fitted with a robust least squares to:
   - features on the sheet, followed by LK in the left eye and matched along their rows in the right eye. Features whose disparity misses the sheet by over 3 px are dropped. These are the rope, the pole, and what's behind the sheet.
   - the outline of SAM's mask, the same mask the 2D tracker uses.
4. **Output.** All four corners and the center are projected back every frame, including corners that are out of view. A corner projected outside the frame counts as unlabeled.

The right eye's frames are not in the saved SW-38 data, so they were rebuilt from the SVO2 with the import's `camera.json` recipe. The left eye rebuilt the same way matches the frames Krill served to within 0.03 px.

## Results

The same 38 boxes are scored as in `zed.sh`. The first number in each column is the median and the second is the 90th percentile, both in video px.

- **Box** is each box's farthest keypoint, centers included, as in the tracking check.
- **Corners** pools the four sheet corners and leaves out the center.

| | 2D (SW-38 baseline) box | Stereo box | 2D corners | Stereo corners |
|---|---|---|---|---|
| all (38) | 33.5 / 75.3 | **20.2 / 37.4** | 16.1 / 42.4 | **10.7 / 28.3** |
| turns (11) | 27.6 / 42.5 | 15.0 / 27.4 | 14.3 / 37.3 | 9.2 / 27.3 |
| elsewhere (27) | 35.4 / 79.5 | 23.4 / 38.1 | 16.2 / 45.3 | 12.0 / 31.0 |
| `sos-turn` (24) | 31.5 / 42.1 | 16.6 / 30.4 | 14.7 / 34.4 | 9.0 / 19.1 |
| `hammer-near` (10) | 70.2 / 94.1 | 34.7 / 45.0 | 38.4 / 78.2 | 23.4 / 36.7 |
| `sos-crate` (4) | 20.9 / 36.1 | 21.1 / 29.6 | 10.3 / 24.5 | 6.3 / 21.8 |

Per keypoint over all boxes (2D → stereo):

| Keypoint | 2D | Stereo |
|---|---|---|
| sign_tl | 13.7 / 38.7 (38 boxes) | 12.6 / 25.5 (38) |
| sign_tr | 11.2 / 67.7 (38) | 10.5 / 23.8 (38) |
| sign_br | 30.9 / 39.6 (24) | 8.7 / 31.1 (32) |
| sign_bl | 21.3 / 47.8 (36) | 11.3 / 34.4 (36) |
| sign_center | 7.7 / 16.2 (23) | 13.6 / 32.3 (32) |

Stereo places the bottom right on 9 `hammer-near` boxes. The 2D tracker never places that corner there, because it was out of frame on the first box. Stereo places it on one `sos-turn` box fewer than 2D. Restricted to the keypoints 2D also placed, stereo is 18.9 / 36.4 box and 10.3 / 27.4 corners. The center gets worse: 10.7 / 22.5 against 2D's 7.7 / 16.2 on the same 23 boxes.

Overlays are in `~/krill-agents/SW-47/overlays/` and `comparison.jpg`: posed in green, 2D in blue, stereo in red.

### What each part adds

All rows cover all 38 boxes. The first number in each column is the median and the second is the 90th percentile, in px.

| Variant | Box | Corners | `hammer-near` box |
|---|---|---|---|
| stereo + mask outline (as above) | 20.2 / 37.4 | 10.7 / 28.3 | 34.7 / 45.0 |
| disparities only on the first box (`--mono`) | 21.8 / 49.4 | 10.7 / 33.7 | 48.1 / 56.6 |
| no mask outline | 24.1 / 68.6 | 13.7 / 53.8 | 66.9 / 79.7 |
| no mask outline, `--mono` | 21.5 / 62.5 | 13.8 / 46.2 | 59.6 / 68.7 |
| US Letter 21.6 × 27.9 cm instead of measured | 21.7 / 127.7 | 11.9 / 47.6 | 90.5 / 160.8 |

On the two `gate_sos` tracks, most of the gain comes from fitting one rigid rectangle to SAM's outline and to the features each frame. The 2D tracker snaps corners separately. With and without later disparities, `sos-turn` scores 16.6 / 30.4 and 16.9 / 29.8. The right eye matters most on `hammer-near`, a sign 0.6–0.8 m away that is steeply slanted and half out of frame. There, depth cuts the p90 from 57 to 45 px and places the corner the 2D tracker can't.

### Matching corners along their rows

Matching a corner's own patch along its row, which is what the issue's plan asks for, is biased. A corner patch on a sheet's blank margin is mostly whatever is behind the sheet. `stereo.py --corners` compares each posed corner's match with the sheet's plane:

| Track | Corners | Corner minus plane, median | abs. median / p90 | Below the plane |
|---|---|---|---|---|
| `sos-turn` | 84 | −0.79 px | 0.87 / 2.39 px | 92% |
| `hammer-near` | 36 | −3.53 px | 3.85 / 8.61 px | 89% |
| `sos-crate` | 16 | −1.22 px | 1.55 / 4.35 px | 81% |

At 1.5 m, 1 px of disparity is about 3.4 cm of depth. That is too much to fit a 20 cm sheet's slant from its corners. The prototype therefore takes each corner's depth from the sheet's plane. During prototyping, adding the corners' own disparities to the fit changed nothing (`sos-turn` median 19.9 → 20.1 px). Masking the patch to the sheet made some matches jump to wrong peaks.

### The sheet's size

The two signs measure 26.4–27.7 cm tall on their first boxes. The width ranges from 13.6 to 28.9 cm, because it depends on the depth difference across a slanted sheet. Over all posed boxes, the medians from the plane are 17.6 × 27.2 cm for `gate_sos` and 18.2 × 26.9 cm for `gate_hammer`. The heights fit US Letter (27.9 cm) but the widths don't (21.6 cm).

Two explanations are possible: the signs aren't Letter, or the corrected pair underestimates depth differences. The `camera.json` Snell model is simulated, not measured underwater. Forcing Letter breaks `hammer-near` (see the table above). Since the fit leans on the image outline, a size measured on the first box works even when it's off. **A trustworthy "known size" needs the signs measured, and the stereo depth scale checked against something of known size in the water.**

## Limits

- **Signs, not crate rims.** Rim drift on the near wall is the problem this spike was meant for, and it isn't tested here. A sign is a flat sheet hanging in open water, so the 2D tracker's floor parallax never arises. The crates in these recordings are empty milk crates, carried or hanging, seen from the side and partly behind the signs and the swimmer. No 2D baseline exists on them, so labeling a few would not have given a comparison "on the same tracks". Getting one would need new SAM runs and 2D runs.
- **Agent labels, 38 boxes, 3 tracks.** The `hammer-near` 2D baseline moves by 15–25 px with SAM mask noise (46 px in the app, 70 px with the saved masks).
- **Tuned on the same boxes.** The prototype's weights and thresholds were chosen on these boxes: the outline's weight, the 3 px depth gate, plane depth on the first box, and measured size. The ablation table shows how much each choice matters, but there's no held-out set.
- **Different conditions from the 2D tracker.** The prototype runs on full 1920 px frames, while the worker tracks at 1024 px. It takes about 60 ms a frame in plain Python and SciPy on the CPU, including reading both eyes.

## Recommendation

**Don't build the stereo tracker yet. Build its 2D half first.**

Most of the measured gain (box p90 75 → 37–49 px, corners 42 → 28–34 px) comes from treating the sheet as one rigid rectangle fitted to SAM's outline and to features on it. That works from the left eye alone, given an aspect ratio. It would also apply to GoPro footage, where every labeled bin track is.

That 2D half is the next step: a pose-fitted quad in `keypoints.py`'s tracking step, scored with `walls.sh` and `overlay.sh` on the GoPro bin tracks, where rim drift was measured.

Stereo earned its keep only on the close, slanted sign. Revisit it when either of these exists:

1. ZED footage of the bins, labeled by a person. This would test the case stereo is meant for: rejecting floor features by depth when the crate's near wall moves against the floor.
2. A measured underwater calibration and known sign sizes. Then the depth and size from the pair can be trusted.

If it is built, take corner depth from a plane fitted to features inside the sheet, not from each corner's own row match.
