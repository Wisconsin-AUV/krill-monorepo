# Water constants

Constants for the underwater augmentation's model, applied per channel to linear light (sRGB decoded, 0–1):

    I = J·exp(−β_attn·d) + B_inf·(1 − exp(−β_bs·d))

They live in `worker/src/krill_worker/water.py`, in B, G, R order as OpenCV loads images.

| | B | G | R |
|---|---|---|---|
| β_attn (1/m) | 0.03 | 0.10 | 0.70 |
| β_bs (1/m) | 0.028 | 0.073 | 0.17 |
| B_inf (linear 0–1) | 0.40 | 0.08 | 0.00 |

d, the water added between camera and scene, is sampled uniformly from 0 to 5 m.

## Published starting point

`published.py` projects pure water onto camera channels. Pool water is filtered, chlorinated fresh water with no phytoplankton, so pure water is a closer starting point than the clearest ocean water (Jerlov type I).

- Absorption: Pope & Fry 1997, "Absorption spectrum (380–700 nm) of pure water. II. Integrating cavity measurements", Appl. Opt. 36(33):8710–8723.
- Scattering: Smith & Baker 1981, "Optical properties of the clearest natural waters (200–800 nm)", Appl. Opt. 20(2):177–184, Table 1, pure freshwater (Morel 1974): 0.0022/m at 500 nm, falling as λ^−4.32.
- Projection to wideband channels: Akkaynak & Treibitz 2018, "A Revised Underwater Image Formation Model", CVPR, Eq. 14 (β_attn, their β^D) and Eq. 18 (β_bs, their β^B). Akkaynak et al. 2017, "What Is the Space of Attenuation Coefficients in Underwater Computer Vision?", CVPR, shows these depend on the camera, the range, and the light as well as the water.
- Camera: the sRGB standard observer, from the CIE 1931 color matching functions (Wyman, Sloan & Shirley 2013, JCGT 2(2), multi-lobe fit).

Lights at 4000 K, reaching the scene through 2 m of water, range 1–5 m:

| | B | G | R |
|---|---|---|---|
| β_attn, sensor without negative lobes (`--clip`) | 0.013 | 0.055–0.057 | 0.18–0.20 |
| β_attn, sRGB observer | about 0 | 0.051–0.053 | 0.28–0.31 |
| β_bs, sensor without negative lobes | 0.012 | 0.040–0.041 | 0.041–0.050 |

With 6500 K lights, or 0–4 m of water above the scene, the sensor without negative lobes moves by at most 0.003 in B and G and 0.04 in R. The sRGB observer's red goes negative in blue-green light, so its β_bs is meaningless and its red β_attn reaches 0.40 at 6500 K.

## Checked against our footage

`fit.py` uses the two ZED recordings from 2026-11-20 (`run_20261120_212622`, `run_20261120_224007`, SN 59343135), with the scenes in `scenes.json`: the floor of the deep pool from a camera resting 0.28 m above it (`corner`, `grate`, `lane-wall`), and the lane floor from 1.7–2.6 m above it (`lanes-*`).

```
PYTHONPATH=~/svo-tools/pylib python3 scripts/water/fit.py \
    --data ~/svo-data --conf ~/svo-calib/SN59343135.conf --out /tmp/water
```

Depth is the factory calibration with Snell refraction at a flat port (n = 1.333), not a measured underwater calibration. Each floor pixel's range is where its ray meets a plane fitted to the floor.

- Stereo agrees with the floor plane within 2.1–3.5% (median) in every scene.
- The camera sits 1.70–2.64 m above the lane floor, as expected near the surface of a pool about 2 m deep.
- A one-off check, not in `fit.py`: on `lanes-8040` the lane lines measure 0.27 m wide on the floor plane (the usual standard is 0.25 m) and 2.77 m apart (2.52–2.69 m on `lanes-8580`). If the lanes are 2.5 m, ranges run up to 10% long, and every β up to 10% low.

### What the footage measures

Color along the floor tile, as ratios to blue, so vignetting, caustics, exposure, and the lights' falloff cancel:

| Scene | G−B (1/m) | Range (m) | R−B (1/m) | Range (m) |
|---|---|---|---|---|
| corner | 0.083 | 0.7–4.2 | 1.105 | 0.7–1.5 |
| grate | 0.094 | 0.7–2.3 | 0.663 | 0.7–1.7 |
| lane-wall | 0.069 | 0.7–4.9 | 0.660 | 0.8–2.0 |
| lanes-8100 | 0.075 | 3.5–10.5 | | |
| lanes-8280 | 0.066 | 5.5–11.7 | | |
| lanes-8580 | 0.060 | 4.7–11.7 | | |
| median | 0.072 | | 0.663 | |

Residuals are 0.01–0.05 in log ratio. The lane scenes have no red to measure: the camera renders it as 0 there. Red is only used where it is well above zero (linear > 0.06), since the camera's tone curve and color matrix bend it near zero. The `corner` scene's red runs fast because its far floor lies in the walls' shadow.

Lane line beside tile at the same range, on the lane scenes, gives B_inf for a given β_bs. With the constants' β, B_inf comes out at 0.57 of a white tile's blue (`lanes-8580`) and 0.08–0.12 of its green (three scenes). The fit's rms error in log(tile/line) is 4.2–9.3%, against 3.6–8.5% for the best β on a 0–1.5 grid. A one-off look at the far end of the pool (a wall 12–16 m away by stereo, on `lane-wall` and `lanes-8580`) finds it at (0.27–0.59, 0.075–0.24, 0) of a near white tile. That is an upper bound on B_inf, since some of the wall still shows through.

### What it can't measure

- β_attn of blue on its own. The tile's absolute level falls with range as much from vignetting and the walls' shadows as from the water: the near floor lies at the bottom corners of the frame, the far floor in the middle.
- β_bs apart from B_inf. Within 12 m in blue and green, backscatter grows almost linearly, so only B_inf·β_bs is fixed, and the tile/line ratio can't separate attenuation from backscatter either: the best grid fits put β_attn near 0.
- Blue in `lanes-8040` and `lanes-8100`, whose tiles clip.

## Picks

- β_attn,B = 0.03: above pure water's 0.013 for particles in the pool. Read off the tile's blue level in the middle columns, blue falls about 0.02/m on `lanes-8580` and 0.04/m on `lane-wall`, with vignetting and shadow in both.
- β_attn,G = 0.10: blue plus the measured G−B, 0.072 (0.060–0.094). Pure water gives G−B 0.04–0.05.
- β_attn,R = 0.70: blue plus the measured R−B, 0.66–1.1, taking the low end. That's 2–4× pure water's 0.18–0.31. The augmentation works on frames as cameras render them, and ours renders red gone by 3 m.
- β_bs: β_attn times pure water's β^B/β^D (0.92, 0.73, 0.24).
- B_inf: about half a white tile's blue and a tenth of its green, as both the tile/line ratio and the far end of the pool show, times a white tile's level of about 0.85. Red is 0, as the camera shows it.
- d from 0 to 5 m: the lane floor is still sharp at 12 m in our footage, and 5 m of added water puts objects filmed at 1–5 m out to 6–10 m, about as far as the sub needs to find a prop.
