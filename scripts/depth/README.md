# Depth accuracy on pool geometry

`pool.py` measures the depth Krill stores for ZED videos against the flat walls and floor of the pool, so camera profiles and stereo settings can be compared with numbers. It runs in one command from a recording, with no Krill stack:

```sh
PYTHONPATH=~/svo-tools/pylib python3 scripts/depth/pool.py \
    ~/svo-data/run_20261120_224007_repaired.svo2 --out /tmp/pool
```

It takes about 40 s, most of it decoding the recording up to the frame. It needs Go, ffmpeg, numpy, opencv-contrib and matplotlib. `--out` gets the corrected pair, the depth and its mask as Krill stores them, `results.json` and `pool.png`.

It measures the product, not a copy of it:

- The pair is corrected by Krill's import code. `api/cmd/zedframes` calls `ingest.ExtractZEDFrames`, which decodes the SVO2 with ffmpeg, remaps both eyes and writes JPEGs at quality 92, as an import does. It also writes the `camera.json` that import would store.
- Depth comes from `krill_worker.depth.compute` with the settings Krill stores depth with. On the corner frame it gives the same numbers as depth a scratch Krill stack computed for the same frame through import and a worker: 72.6% valid, 2.165 m at the frame's centre.

Options:

- `--conf`, `--no-snell`, `--n`, `--water-focal-length` set the camera profile. Use `--conf` to compare a measured underwater calibration with the baseline.
- `--settings '{"min_confidence": 0}'` overrides any field of `krill_worker.depth.Settings`.
- `--reuse` skips decoding and reuses the pair already in `--out`.
- `--regions`, `--frame`, `--fps` pick another frame and its outlines. The defaults come from `corner.json`.
- `--tile-mm` sets the real tile pitch. The default is 25.4 mm (see below).

## What it measures

`corner.json` outlines three flat surfaces in the corner frame: the floor and two walls. It's video frame 800 of a 5 fps import of run 224007, which is frame 2399 of the recording.

The outlines were placed by an agent by eye, not a human. They stay 40 px or more from the seams, from the coved tiles at the base of the walls, from the walls' corner, and from the 192 px strip the right eye never sees. They're stored in the raw left eye's pixels and mapped through each run's `camera.json`, so they land on the same tiles under any profile.

For each surface, errors are the median and 90th percentile of their size over its valid pixels:

| Result | Meaning |
|---|---|
| `distance_mm` | Each valid pixel's distance from a plane fitted to the surface. RANSAC keeps points within 2% of their depth of a plane. The plane is then refitted to those points, minimising (distance / depth)², because stereo noise grows with depth squared. Every valid pixel counts, inliers or not. |
| `depth_error_mm`, `depth_error_pct` | Each pixel's depth less the depth where its ray meets the plane. On a surface seen at a slant, like the floor from 0.27 m above it, a big depth error moves a point only a little off the plane, so this is the fairer number. |
| `disparity_error_px` | The same error as disparity in frame pixels, which stereo noise is roughly constant in. |
| `wrong` | The share of valid pixels whose depth is off by more than 10%. |
| `angles_deg` | Between each pair of planes. The pool's walls and floor meet at 90°. |
| `pitch` | The tile pitch. The frame is resampled onto the fitted plane at 1 mm per pixel, with axis u along the surface's seam with another surface. The grout lattice's period along u and v is read from the autocorrelation of 256 mm windows. Depth places the plane, so a depth scale error shows up as the same error in the pitch. |

`tile.scale` is the median pitch over every window and both axes, divided by the real pitch. Lateral position is (x − cx)·B/d, so the pitch checks the baseline and disparity. The focal length only enters through depth along the view, which the 90° angles and equal u and v pitches on slanted surfaces check.

## Baseline: factory calibration + Snell

Measured 2026-12-05 with profile settings rectify and Snell n 1.333 at automatic focal, on `SN59343135.conf`. The corrected focal length is 1329.25 px and the baseline 49.88 mm. Depth used Krill's default settings: half scale, 96 disparities, block 7, WLS λ 8000 σ 1.2, confidence cut 128. Full output is in `baseline.json`.

The whole frame is 72.6% valid.

| Surface | Depth | Valid | Distance from plane, median / p90 | Depth error, median / p90 | Disparity error, median / p90 | Wrong |
|---|---|---|---|---|---|---|
| floor | 0.62–3.16 m | 82% | 2.1 / 7.2 mm | 6.8 / 34 mm (0.78 / 2.7%) | 0.58 / 1.65 px | 4.8% |
| left wall | 1.95–2.55 m | 94% | 15.5 / 43 mm | 16.5 / 48 mm (0.76 / 2.1%) | 0.23 / 0.61 px | 0% |
| right wall | 1.29–2.54 m | 74% | 10.9 / 27 mm | 11.7 / 32 mm (0.69 / 1.7%) | 0.26 / 0.64 px | 0.75% |

Angles between the planes:

| Planes | Angle |
|---|---|
| floor / right wall | 89.9° |
| floor / left wall | 88.7° |
| left wall / right wall | 82.7° |

Tile pitch, median of 256 mm windows (interquartile range in brackets):

| Surface | Windows | Along u | Along v |
|---|---|---|---|
| floor | 45 | 25.41 mm (25.23–25.55) | 25.55 mm (25.31–25.71) |
| left wall | 29 | 26.10 mm (25.69–26.72) | 24.73 mm (24.49–24.97) |
| right wall | 73 | 25.49 mm (25.39–25.57) | 25.47 mm (25.38–25.54) |
| all | 255 | 25.48 mm, ×1.003 of 25.4 mm | |

Pitch changes by 0.28% per metre of range from 0.8 to 2.6 m.

### The tile pitch is assumed, not measured

The pool's tile size isn't recorded anywhere. Earlier pool measurements used lane lines, not tiles.

The frame shows small square mosaic tiles. On the left wall, about 2.3 m away, the grout lines are about 15 px apart up the wall. That puts the pitch near an inch, not 2 inches.

The default `--tile-mm 25.4` assumes the US standard 1-inch mosaic on 1-inch centres. Metric 25 mm mosaics are often laid at about 26–27 mm centres. If the pool has those, depth reads 3–6% short rather than 0.3% long.

**This needs a tape measure.** Measure across 20 tiles, grout line to grout line, on a wall and on the floor. The pitch is the length divided by 20; it's 508 mm if the tiles are 1 inch. Then rerun with `--tile-mm` set to it.

## Comparisons on the same frame

| Run | Frame valid | Floor depth error p90 | Right wall depth error p90 | Floor wrong | Right wall wrong |
|---|---|---|---|---|---|
| baseline (confidence cut 128) | 72.6% | 2.7% | 1.7% | 4.8% | 0.75% |
| confidence cut 0 | 89.8% | 6.1% | 2.4% | 9.0% | 5.2% |
| confidence cut 192 | 72.1% | 2.7% | 1.7% | 4.8% | 0.68% |
| confidence cut 240 | 59.6% | 220% | 1.7% | 10.3% | 0.67% |
| factory air (`--no-snell`) | 57.0% | 254% | 56% | 69% | 28% |

The left wall barely changes across these.

## Findings

- With Snell, the right wall and floor fit their planes with a median depth error under 0.8%. The right wall's p90 is 1.7%, and the two planes meet at 89.9°. The lines where the fitted planes meet land on the seams and the corner in the frame (dashed in `pool.png`).
- The scale looks right to about 0.3% if the tiles are 1 inch. The pitch doesn't drift with range, and u and v agree on the slanted right wall and floor.
- The left wall is the weak spot:
  - It meets the right wall at 82.7° rather than 90°.
  - Against 25.4 mm, its pitch is 2.8% long across the wall and 2.6% short up it. A plane turned a few degrees about the vertical would give that.
  - It fills the left third of the frame, where the Snell model bends rays most. A measured underwater calibration should show whether the model is the cause.
- The walls carry vertical bands about ±40 mm deep. On the right wall the error follows the plane's sub-pixel disparity, between −0.24 and +0.03 px at half scale, which is SGBM's pixel locking. The left wall's bands follow it far less, so they come from something else.
- 4.8% of the floor's valid pixels, 84% of them in the bottom-right corner, have a confident depth of 2.6–3.7 m where the floor is 0.7–1.0 m away. Raising the confidence cut doesn't remove them.
- The confidence cut is worth keeping. Without it the floor's p90 depth error goes from 2.7% to 6.1%, and its wrong pixels from 4.8% to 9.0%. Any cut from 64 to 192 gives the same numbers. A cut of 240 leaves 37% of the floor, and a larger share of what remains is wrong.
- Factory calibration without Snell gives depth no plane fits: 30–51% inliers.
