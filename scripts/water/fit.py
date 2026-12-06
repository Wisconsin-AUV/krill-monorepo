"""Check the water constants in krill_worker/water.py against the pool floor
in ZED stereo footage, for the model

    I = J·exp(-β_attn·d) + B_inf·(1 - exp(-β_bs·d))

per color channel, in linear light. Each scene in scenes.json is a stretch of
an SVO2 recording; its frames are rectified for water (the factory calibration
with Snell refraction at a flat port), matched for depth, and the median taken
over them so caustics average out. The floor is the largest plane in the
lower half of the image, and each floor pixel's range is where its ray meets
that plane, which is steadier than the raw stereo range far away.

Floor pixels are split into bright tile and dark lane line by how they compare
with the floor at the same range. Two things are measured, both as ratios so
that vignetting, caustics, the lights' falloff across the floor, exposure, and
white balance cancel:

  color   log(G/B) and log(R/B) of the tile fall with range at β_G - β_B and
          β_R - β_B, as long as backscatter is small against the tile.
  tile/line, side by side at the same range: (rho_t·e + f) / (rho_l·e + f), with
          e = exp(-β_attn·d), f = 1 - exp(-β_bs·d), rho = J / B_inf. With the
          constants' β this fixes rho, and so B_inf against the tile's level.

The absolute level of the tile can't give β_attn itself: the near floor sits
at the bottom corners of the frame and the far floor in the middle, so
vignetting and the walls' shadows move it as much as the water does.

    PYTHONPATH=~/svo-tools/pylib python3 scripts/water/fit.py \\
        --data ~/svo-data --conf ~/svo-calib/SN59343135.conf --out /tmp/water

Needs numpy, opencv-contrib (for the WLS disparity filter), mcap, av, and
matplotlib. Decoded scenes are cached in --out, so reruns are quick.
"""

import argparse
import configparser
import importlib.util
import json
import struct
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import av
import cv2
import matplotlib
import numpy as np
import numpy.typing as npt
from mcap.reader import make_reader

matplotlib.use("Agg")
import matplotlib.pyplot as plt

Array = npt.NDArray[np.float64]

N_WATER = 1.333
WIDTH, HEIGHT = 1920, 1080
# Focal length of the ideal pinhole each eye becomes behind the flat port. Any
# value works for depth; this one keeps the rectified view about as wide as
# the water lets the lens see.
F_WATER = 1314.0
# SGBM at half resolution: more texture per block on the tiles, fewer holes.
MATCH_SCALE = 0.5
DISPARITIES = 96
BLOCK = 7

# Floor plane: fitted to points this close, where disparity is still several
# pixels, and kept where the stereo range agrees with it this well.
PLANE_MAX_RANGE = 7.0
PLANE_AGREE = 0.08
# Floor pixels beyond this meet the plane at so shallow an angle that a small
# tilt error moves them meters.
MAX_RANGE = 12.0
# A pixel this much darker than the floor at its range is lane line, this much
# brighter or more is tile; the edges between are dropped.
LINE_BELOW = 0.55
TILE_ABOVE = 0.8
EDGE = 4
# Range bins grow 4% each, so far bins, a few rows of pixels each, still hold
# enough of them. Line and tile are compared within column blocks.
MIN_RANGE = 0.3
RANGE_STEP = 1.04
BLOCK_WIDTH = 128
BLOCK_PIXELS = 30
MIN_BLOCKS = 2
MIN_BINS = 8
BIN_PIXELS = 300
# Tile beside line over less range than this can't tell backscatter from noise.
MIN_SPAN = 4.0
# Linear values at or above this are taken as clipped; red below this is
# where the camera's tone curve and color matrix bend it toward zero.
CLIPPED = 0.9
RED_FLOOR = 0.06

BETAS = np.round(np.arange(0.0, 1.5005, 0.005), 4)
CHANNELS = "BGR"


@dataclass
class Rig:
    maps: tuple[tuple[Array, Array], tuple[Array, Array]]
    f: float
    baseline: float
    ray: Array  # length of each rectified pixel's ray per unit of depth
    dirs: Array  # unit ray of each rectified pixel, rectified camera frame


def rig(conf: Path) -> Rig:
    """Factory (in-air) calibration, with each eye turned into an ideal
    pinhole in water by refracting its rays at a flat port, then rectified as
    a pair."""
    c = configparser.ConfigParser()
    c.read(conf)

    def cam(sec: str) -> tuple[Array, Array]:
        s = c[sec]
        k = np.array(
            [[float(s["fx"]), 0, float(s["cx"])], [0, float(s["fy"]), float(s["cy"])], [0, 0, 1]]
        )
        return k, np.array([float(s[n]) for n in ("k1", "k2", "p1", "p2", "k3")])

    kl, dl = cam("LEFT_CAM_FHD")
    kr, dr = cam("RIGHT_CAM_FHD")
    st = c["STEREO"]
    # ZED stores the right eye's rotation as a Rodrigues vector split across
    # RX/CV/RZ, CV being the Y axis.
    rot, _ = cv2.Rodrigues(
        np.array([float(st["RX_FHD"]), float(st["CV_FHD"]), float(st["RZ_FHD"])])
    )
    t = np.array([-float(st["Baseline"]), float(st["TY"]), float(st["TZ"])]).reshape(3, 1) / 1000
    kw = np.array([[F_WATER, 0, WIDTH / 2], [0, F_WATER, HEIGHT / 2], [0, 0, 1]])
    r1, r2, p1, p2, *_ = cv2.stereoRectify(
        kw, np.zeros(5), kw, np.zeros(5), (WIDTH, HEIGHT), rot, t, alpha=0
    )
    uu, vv = np.meshgrid(np.arange(WIDTH, dtype=np.float64), np.arange(HEIGHT, dtype=np.float64))

    def water_map(k: Array, d: Array, r: Array, p: Array) -> tuple[Array, Array]:
        rays = np.stack([uu.ravel(), vv.ravel(), np.ones(uu.size)], 1) @ np.linalg.inv(p[:, :3]).T
        rays = rays @ r
        xw, yw = rays[:, 0] / rays[:, 2], rays[:, 1] / rays[:, 2]
        rw = np.hypot(xw, yw)
        ra = np.tan(np.arcsin(np.clip(N_WATER * np.sin(np.arctan(rw)), -0.9999, 0.9999)))
        s = ra / np.maximum(rw, 1e-12)
        pts = np.stack([xw * s, yw * s, np.ones_like(xw)], 1).reshape(-1, 1, 3)
        px, _ = cv2.projectPoints(pts, np.zeros(3), np.zeros(3), k, d)
        px = px.reshape(HEIGHT, WIDTH, 2).astype(np.float32)
        return px[..., 0], px[..., 1]

    f = float(p1[0, 0])
    x, y = (uu - p1[0, 2]) / f, (vv - p1[1, 2]) / f
    ray = np.sqrt(1 + x**2 + y**2)
    return Rig(
        maps=(water_map(kl, dl, r1, p1), water_map(kr, dr, r2, p2)),
        f=f,
        baseline=abs(float(t[0, 0])),
        ray=ray,
        dirs=np.stack([x, y, np.ones_like(x)], -1) / ray[..., None],
    )


def frames(path: Path, wanted: set[int]) -> Iterator[tuple[int, npt.NDArray[np.uint8]]]:
    """Side-by-side BGR frames at the wanted indices. Decoding starts at each
    wanted frame's keyframe, one every 15 frames."""
    codec = av.CodecContext.create("h264", "r")
    last, i = max(wanted), 0
    with path.open("rb") as f:
        for _, channel, msg in make_reader(f).iter_messages():
            if not channel.topic.endswith("side_by_side"):
                continue
            if i > last:
                return
            key = i - i % 15
            if any(j in wanted for j in range(key, key + 15)):
                _, size = struct.unpack_from("<II", msg.data)
                for fr in codec.decode(av.Packet(msg.data[8 : 8 + size])):
                    if i in wanted:
                        yield i, fr.to_ndarray(format="bgr24")
            i += 1


def disparity(left: npt.NDArray[np.uint8], right: npt.NDArray[np.uint8]) -> Array:
    small = [
        cv2.resize(x, None, fx=MATCH_SCALE, fy=MATCH_SCALE, interpolation=cv2.INTER_AREA)
        for x in (left, right)
    ]
    a, b = (cv2.cvtColor(x, cv2.COLOR_BGR2GRAY) for x in small)
    lm = cv2.StereoSGBM_create(
        0,
        DISPARITIES,
        BLOCK,
        P1=8 * 3 * BLOCK**2,
        P2=32 * 3 * BLOCK**2,
        disp12MaxDiff=1,
        uniquenessRatio=10,
        speckleWindowSize=200,
        speckleRange=2,
        mode=cv2.STEREO_SGBM_MODE_SGBM_3WAY,
    )
    rm = cv2.ximgproc.createRightMatcher(lm)
    wls = cv2.ximgproc.createDisparityWLSFilter(lm)
    wls.setLambda(8000)
    wls.setSigmaColor(1.2)
    d = wls.filter(lm.compute(a, b), small[0], disparity_map_right=rm.compute(b, a))
    d = cv2.resize(
        d.astype(np.float32) / 16 / MATCH_SCALE, (WIDTH, HEIGHT), interpolation=cv2.INTER_NEAREST
    )
    # The right eye never sees the leftmost columns.
    d[:, : int(DISPARITIES / MATCH_SCALE)] = 0
    return np.where(d > 0.5, d, np.nan).astype(np.float64)


def linear(im: npt.NDArray[np.uint8]) -> Array:
    x = im.astype(np.float64) / 255
    return np.where(x <= 0.04045, x / 12.92, ((x + 0.055) / 1.055) ** 2.4)


def srgb(x: Array) -> Array:
    x = np.clip(x, 0, 1)
    return np.where(x <= 0.0031308, x * 12.92, 1.055 * x ** (1 / 2.4) - 0.055)


def decode(scene: dict[str, Any], data: Path, r: Rig, cache: Path) -> dict[str, Array]:
    if cache.exists():
        with np.load(cache) as z:
            return dict(z)
    first, last, step = scene["frames"]
    images, disps = [], []
    for _, sbs in frames(data / scene["svo2"], set(range(first, last + 1, step))):
        left, right = (
            cv2.remap(x, *m, cv2.INTER_LINEAR)
            for x, m in zip((sbs[:, :WIDTH], sbs[:, WIDTH:]), r.maps, strict=True)
        )
        images.append(linear(left))
        disps.append(disparity(left, right))
    out = {
        "image": np.median(np.stack(images), 0).astype(np.float32),
        "range": (r.f * r.baseline / np.nanmedian(np.stack(disps), 0) * r.ray).astype(np.float32),
    }
    np.savez_compressed(cache, **out)
    return out


def floor(rng: Array, r: Rig, seed: int = 0) -> tuple[Array, Array, Array]:
    """RANSAC plane through the lower half's near points, below the camera.
    Returns the plane (unit normal n, offset o with n·p = o), each pixel's
    range along its ray to the plane, and which pixels' stereo range agrees."""
    pts = r.dirs * rng[..., None]
    lower = np.zeros(rng.shape, bool)
    lower[HEIGHT // 2 :] = True
    cand = pts[lower & np.isfinite(rng) & (rng < PLANE_MAX_RANGE)]
    gen = np.random.default_rng(seed)
    cand = cand[gen.choice(len(cand), min(len(cand), 50_000), replace=False)]
    norm = np.linalg.norm(cand, axis=1)
    best, best_n, best_o = 0, np.zeros(3), 0.0
    for _ in range(800):
        a, b, c = cand[gen.choice(len(cand), 3, replace=False)]
        n = np.cross(b - a, c - a)
        if np.linalg.norm(n) < 1e-9:
            continue
        n /= np.linalg.norm(n)
        o = n @ a
        if o < 0:
            n, o = -n, -o
        # Image y points down, so a floor below the camera has a normal
        # pointing down the image and sits some way off.
        if n[1] < 0.7 or o < 0.15:
            continue
        k = int((np.abs(cand @ n - o) / norm < 0.02).sum())
        if k > best:
            best, best_n, best_o = k, n, o
    near = np.abs(cand @ best_n - best_o) / norm < 0.02
    p = cand[near]
    centroid = p.mean(0)
    n = np.linalg.svd(p - centroid, full_matrices=False)[2][-1]
    o = float(n @ centroid)
    if o < 0:
        n, o = -n, -o
    along = r.dirs @ n
    hit = np.where(along > 1e-6, o / np.maximum(along, 1e-6), np.nan)
    agree = np.isfinite(rng) & (np.abs(rng - hit) < PLANE_AGREE * hit)
    return np.append(n, o), hit, agree


def floor_mask(rng: Array, hit: Array, r: Rig) -> Array:
    """Floor pixels: below the topmost row of each column where stereo agrees
    with the plane, and not on anything stereo puts in front of it. Agreement
    is judged in disparity, whose error doesn't grow with range, so the far
    floor, with only a few pixels of disparity left, still counts."""
    to_disp = r.f * r.baseline * r.ray
    want = to_disp / hit
    got = to_disp / rng
    agree = np.isfinite(rng) & (np.abs(got - want) < np.maximum(PLANE_AGREE * want, 1.0))
    a = cv2.morphologyEx(agree.astype(np.uint8), cv2.MORPH_OPEN, np.ones((9, 9), np.uint8)) > 0
    top = np.where(a.any(0), a.argmax(0), HEIGHT)
    below = np.arange(HEIGHT)[:, None] >= top[None, :]
    return np.isfinite(hit) & (hit < MAX_RANGE) & below & (agree | ~np.isfinite(rng))


def classes(image: Array, hit: Array, mask: Array) -> tuple[Array, Array]:
    """Tile and lane-line masks among floor pixels, by luminance against the
    floor's median at the same range, shrunk away from their edges."""
    lum = image @ np.array([0.0722, 0.7152, 0.2126])
    ratio = np.full(lum.shape, np.nan)
    idx = np.digitize(hit, np.arange(0, MAX_RANGE + 0.1, 0.1))
    for i in np.unique(idx[mask]):
        sel = mask & (idx == i)
        ratio[sel] = lum[sel] / np.median(lum[sel])
    k = np.ones((2 * EDGE + 1, 2 * EDGE + 1), np.uint8)
    tile = cv2.erode((mask & (ratio > TILE_ABOVE)).astype(np.uint8), k) > 0
    line = cv2.erode((mask & (ratio < LINE_BELOW)).astype(np.uint8), k) > 0
    return tile, line


@dataclass
class Pairs:
    """Lane line beside tile at the same range, one entry per range bin."""

    d: Array  # mean range of the bin's line pixels
    ratio: Array  # tile over line per channel: median over the bin's column blocks
    tile: Array  # mean tile value per channel, vignetting and all
    line: Array  # mean line value per channel
    w: Array  # column blocks in the bin


def paired(image: Array, hit: Array, tile: Array, line: Array) -> Pairs:
    """Compare line and tile only within the same column block and range bin,
    so vignetting, caustics, and the lights' falloff across the floor are the
    same for both and cancel in their ratio."""
    steps = int(np.log(MAX_RANGE / MIN_RANGE) / np.log(RANGE_STEP)) + 2
    edges = MIN_RANGE * RANGE_STEP ** np.arange(steps)
    nb = WIDTH // BLOCK_WIDTH + 1
    key = np.digitize(np.nan_to_num(hit, nan=0.0), edges) * nb + np.arange(WIDTH) // BLOCK_WIDTH
    size = (len(edges) + 1) * nb

    def sums(m: Array) -> tuple[Array, Array, Array]:
        k = key[m]
        n = np.bincount(k, minlength=size)
        v = np.stack([np.bincount(k, image[m][:, c], minlength=size) for c in range(3)], 1)
        return n, v, np.bincount(k, hit[m], minlength=size)

    nt, vt, _ = sums(tile)
    nl, vl, hl = sums(line)
    ok = (nt >= BLOCK_PIXELS) & (nl >= BLOCK_PIXELS)
    rows: list[tuple[float, Array, Array, Array, int]] = []
    for b in np.unique(np.where(ok)[0] // nb):
        ks = np.where(ok & (np.arange(size) // nb == b))[0]
        if len(ks) < MIN_BLOCKS:
            continue
        mt, ml = vt[ks] / nt[ks, None], vl[ks] / nl[ks, None]
        d = float(hl[ks].sum() / nl[ks].sum())
        rows.append((d, np.median(mt / ml, 0), mt.mean(0), ml.mean(0), len(ks)))
    if not rows:
        return Pairs(*(np.zeros((0, 3)) for _ in range(4)), np.zeros(0))  # type: ignore[arg-type]
    d, ratio, tv, lv, w = zip(*rows, strict=True)
    return Pairs(np.array(d), np.array(ratio), np.array(tv), np.array(lv), np.array(w, float))


def ratio_grid(p: Pairs, c: int) -> tuple[Array, Array, Array]:
    """Squared error in log(tile/line) for every (β_attn, β_bs) on the grid,
    with the best rho_t and rho_l for each. (rho_t·e + f) / (rho_l·e + f) = r
    rearranges to rho_t·e - rho_l·r·e = f·(r - 1), linear in both."""
    r = p.ratio[:, c]
    w = p.w
    e = np.exp(-np.outer(BETAS, p.d))
    f = 1 - e
    a11 = (w * e * e).sum(1)[:, None]
    a12 = -(w * r * e * e).sum(1)[:, None]
    a22 = (w * r * r * e * e).sum(1)[:, None]
    b1 = (e * w) @ (f * (r - 1)).T
    b2 = -(e * w * r) @ (f * (r - 1)).T
    det = a11 * a22 - a12 * a12
    rho_t = (a22 * b1 - a12 * b2) / det
    rho_l = (a11 * b2 - a12 * b1) / det
    num = rho_t[..., None] * e[:, None, :] + f[None, :, :]
    den = rho_l[..., None] * e[:, None, :] + f[None, :, :]
    with np.errstate(invalid="ignore", divide="ignore"):
        sse = (w * (np.log(num / den) - np.log(r)) ** 2).sum(-1)
    sse[~((rho_t > rho_l) & (rho_l >= 0)) | ~np.isfinite(sse)] = np.inf
    return sse, rho_t, rho_l


def tile_color(image: Array, hit: Array, tile: Array) -> Array:
    """Rows of (range, log G/B, log R/B) of the tile, per range bin. Clipped
    pixels are left out, and R/B where red sits near the camera's floor of
    zero, where its tone curve and color matrix bend it."""
    steps = int(np.log(MAX_RANGE / MIN_RANGE) / np.log(RANGE_STEP)) + 2
    edges = MIN_RANGE * RANGE_STEP ** np.arange(steps)
    use = tile & (image.max(-1) < CLIPPED)
    idx = np.digitize(np.nan_to_num(hit, nan=0.0), edges)
    rows = []
    for i in np.unique(idx[use]):
        v = image[use & (idx == i)]
        if len(v) < BIN_PIXELS:
            continue
        lit = v[:, 2] > RED_FLOOR
        red = np.log(np.median(v[lit, 2] / v[lit, 0])) if lit.mean() > 0.8 else np.nan
        d = float(hit[use & (idx == i)].mean())
        rows.append((d, float(np.log(np.median(v[:, 1] / v[:, 0]))), red))
    return np.array(rows).reshape(-1, 3)


def slope(rows: Array, col: int) -> tuple[float, float, float, float] | None:
    """How fast a log color ratio falls per meter, its rms residual, and the
    range it was fitted over."""
    ok = np.isfinite(rows[:, col])
    if ok.sum() < MIN_BINS:
        return None
    d, y = rows[ok, 0], rows[ok, col]
    k, b = np.polyfit(d, y, 1)
    return float(-k), float(np.std(y - (k * d + b))), float(d.min()), float(d.max())


def check(p: Pairs, c: int, a: float, bs: float) -> dict[str, float]:
    """The tile/line ratio with β fixed at the constants: the best rho for them,
    how well that fits against the best (β_attn, β_bs) on the grid, and the
    B_inf it implies on this frame's scale. Bins where the tile clips in this
    channel are left out."""
    keep = p.tile[:, c] < CLIPPED
    q = Pairs(p.d[keep], p.ratio[keep], p.tile[keep], p.line[keep], p.w[keep])
    r, w = q.ratio[:, c], q.w
    e, f = np.exp(-a * q.d), 1 - np.exp(-bs * q.d)
    sw = np.sqrt(w)
    x = np.stack([e, -r * e], 1) * sw[:, None]
    rho_t, rho_l = np.linalg.lstsq(x, f * (r - 1) * sw, rcond=None)[0]
    pred = (rho_t * e + f) / (rho_l * e + f)
    with np.errstate(invalid="ignore"):
        rms = float(np.sqrt((w * (np.log(pred) - np.log(r)) ** 2).sum() / w.sum()))
    sse, _, _ = ratio_grid(q, c)
    i, j = np.unravel_index(int(np.argmin(sse)), sse.shape)
    # The tile's level, J_t·(e + f/rho_t), gives J_t and so B_inf = J_t/rho_t.
    shape = e + f / rho_t
    j_t = float((w * shape * q.tile[:, c]).sum() / (w * shape * shape).sum())
    return {
        "bins": int(keep.sum()),
        "rho_tile": float(rho_t),
        "rho_line": float(rho_l),
        "rms": rms,
        "best_rms": float(np.sqrt(sse[i, j] / w.sum())),
        "best_beta_attn": float(BETAS[i]),
        "best_beta_bs": float(BETAS[j]),
        "J_tile": j_t,
        "B_inf": j_t / float(rho_t) if rho_t > 0 else float("inf"),
    }


def overlay(image: Array, hit: Array, tile: Array, line: Array, path: Path) -> None:
    tint = (srgb(image) * 255).astype(np.uint8)
    tint[tile] = (0.5 * tint[tile] + [0, 110, 0]).astype(np.uint8)
    tint[line] = (0.5 * tint[line] + [0, 0, 160]).astype(np.uint8)
    far = np.nan_to_num(hit, nan=1e9)
    for m in (1, 2, 3, 4, 6, 8, 10):
        cs, _ = cv2.findContours(
            ((far > m) * 255).astype(np.uint8), cv2.RETR_LIST, cv2.CHAIN_APPROX_SIMPLE
        )
        cv2.drawContours(tint, cs, -1, (255, 255, 255), 2)
        ys, xs = np.where(np.abs(np.nan_to_num(hit) - m) < 0.03)
        if len(xs):
            k = int(np.argmax(xs))
            at = (int(xs[k]) - 70, int(ys[k]) - 6)
            cv2.putText(tint, f"{m} m", at, cv2.FONT_HERSHEY_SIMPLEX, 1.0, (255, 255, 255), 2)
    small = cv2.resize(tint, None, fx=0.5, fy=0.5, interpolation=cv2.INTER_AREA)
    cv2.imwrite(str(path), small, [cv2.IMWRITE_JPEG_QUALITY, 88])


def plot_color(colors: dict[str, Array], water: Any, path: Path) -> None:
    fig, axes = plt.subplots(1, 2, figsize=(14, 5))
    cmap = plt.get_cmap("tab10")
    for col, ax, ch in ((1, axes[0], 1), (2, axes[1], 2)):
        want = water.ATTENUATION[ch] - water.ATTENUATION[0]
        for k, (name, rows) in enumerate(colors.items()):
            s = slope(rows, col)
            if s is None:
                continue
            ok = np.isfinite(rows[:, col])
            d, y = rows[ok, 0], rows[ok, col]
            ax.scatter(d, y, s=9, color=cmap(k), label=f"{name}: {s[0]:.3f}/m")
            # The constants' slope through the scene's own mean.
            dd = np.array([d.min(), d.max()])
            ax.plot(dd, y.mean() - want * (dd - d.mean()), color=cmap(k), lw=1.2)
        ax.set_title(f"log({CHANNELS[ch]}/B) of floor tile; lines: constants' slope {want:.3f}/m")
        ax.set_xlabel("range to the floor (m)")
        ax.grid(alpha=0.3)
        ax.legend(fontsize=8)
    fig.tight_layout()
    fig.savefig(path, dpi=110)
    plt.close(fig)


def plot_ratio(items: list[tuple[str, Pairs]], water: Any, path: Path) -> None:
    fig, axes = plt.subplots(1, 2, figsize=(14, 5))
    cmap = plt.get_cmap("tab10")
    for c, ax in enumerate(axes):
        a, bs = water.ATTENUATION[c], water.BACKSCATTER[c]
        for k, (name, p) in enumerate(items):
            keep = p.tile[:, c] < CLIPPED
            if keep.sum() < MIN_BINS:
                continue
            q = check(p, c, a, bs)
            ax.scatter(p.d[keep], p.ratio[keep, c], s=9, color=cmap(k), label=name)
            dd = np.linspace(p.d[keep].min(), p.d[keep].max(), 100)
            e, f = np.exp(-a * dd), 1 - np.exp(-bs * dd)
            fit = (q["rho_tile"] * e + f) / (q["rho_line"] * e + f)
            ax.plot(dd, fit, color=cmap(k), lw=1.2)
        ax.set_title(f"{CHANNELS[c]}: tile ÷ lane line; lines: β_attn {a}, β_bs {bs}")
        ax.set_yscale("log")
        ax.set_xlabel("range to the floor (m)")
        ax.grid(alpha=0.3, which="both")
        ax.legend(fontsize=8)
    fig.tight_layout()
    fig.savefig(path, dpi=110)
    plt.close(fig)


def load_water() -> Any:
    path = Path(__file__).resolve().parents[2] / "worker/src/krill_worker/water.py"
    spec = importlib.util.spec_from_file_location("water", path)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def main() -> None:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--data", type=Path, required=True, help="directory holding the SVO2 files")
    p.add_argument("--conf", type=Path, required=True, help="ZED factory calibration (SN.conf)")
    p.add_argument("--scenes", type=Path, default=Path(__file__).with_name("scenes.json"))
    p.add_argument("--out", type=Path, required=True)
    args = p.parse_args()
    args.out.mkdir(parents=True, exist_ok=True)
    scenes = json.loads(args.scenes.read_text())["scenes"]
    water = load_water()
    r = rig(args.conf)

    report: dict[str, Any] = {"scenes": {}}
    colors: dict[str, Array] = {}
    items: list[tuple[str, Pairs]] = []
    print("scene         camera above floor  stereo vs plane  tile/line bins")
    for s in scenes:
        z = decode(s, args.data, r, args.out / f"{s['name']}.npz")
        rng = z["range"].astype(np.float64)
        plane, hit, agree = floor(rng, r)
        image = z["image"].astype(np.float64)
        tile, line = classes(image, hit, floor_mask(rng, hit, r))
        overlay(image, hit, tile, line, args.out / f"{s['name']}_floor.jpg")
        err = float(np.median(np.abs(rng[agree] - hit[agree]) / hit[agree]))
        colors[s["name"]] = tile_color(image, hit, tile)
        pairs = paired(image, hit, tile, line)
        if len(pairs.d) >= MIN_BINS and pairs.d.max() - pairs.d.min() >= MIN_SPAN:
            items.append((s["name"], pairs))
        report["scenes"][s["name"]] = {"camera_height": float(plane[3]), "stereo_vs_plane": err}
        span = f"{pairs.d.min():.1f}-{pairs.d.max():.1f} m" if len(pairs.d) else ""
        print(f"{s['name']:<13} {plane[3]:>6.2f} m {100 * err:>15.1f}% {len(pairs.d):>9}  {span}")

    print(
        "\ncolor against blue along the floor tile, per meter (constants: "
        f"G-B {water.ATTENUATION[1] - water.ATTENUATION[0]:.3f}, "
        f"R-B {water.ATTENUATION[2] - water.ATTENUATION[0]:.3f})"
    )
    for col, name in ((1, "G-B"), (2, "R-B")):
        found = []
        for scene, rows in colors.items():
            sl = slope(rows, col)
            if sl is None:
                continue
            found.append(sl[0])
            report["scenes"][scene][name] = sl
            print(
                f"  {name} {scene:<13} {sl[0]:.3f}  rms {sl[1]:.3f}  over {sl[2]:.1f}-{sl[3]:.1f} m"
            )
        if found:
            print(
                f"  {name} median {np.median(found):.3f}, spread {min(found):.3f}-{max(found):.3f}"
            )
    plot_color(colors, water, args.out / "color.png")

    print("\ntile ÷ lane line with the constants' β (B_inf on that frame's scale)")
    for name, pairs in items:
        for c in range(2):
            if (pairs.tile[:, c] < CLIPPED).sum() < MIN_BINS:
                print(f"  {name:<13} {CHANNELS[c]}: tile clipped")
                continue
            q = check(pairs, c, water.ATTENUATION[c], water.BACKSCATTER[c])
            report["scenes"][name][f"ratio_{CHANNELS[c]}"] = q
            print(
                f"  {name:<13} {CHANNELS[c]}: rms {100 * q['rms']:.1f}% (best on the grid "
                f"{100 * q['best_rms']:.1f}% at β_attn {q['best_beta_attn']:.3f}, β_bs "
                f"{q['best_beta_bs']:.3f})  J_tile {q['J_tile']:.3f}  B_inf {q['B_inf']:.3f}"
                f" = {q['B_inf'] / q['J_tile']:.2f} of the tile"
            )
    if items:
        plot_ratio(items, water, args.out / "ratio.png")
    (args.out / "report.json").write_text(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
