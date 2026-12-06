"""Measure Krill's stereo depth against the pool's geometry on one ZED frame.

The pair is corrected by Krill's own import code (api/cmd/zedframes, which
calls the ingest package) and matched by the worker's own depth code
(krill_worker.depth) with the settings Krill stores depth with, so the numbers
describe the depth Krill serves. A regions file (corner.json) outlines the
pool's flat surfaces in the raw left eye; for each one this reports:

  plane     A plane fitted to the surface's valid depth pixels. RANSAC finds
            the points within 2% of their depth of a plane, which is then
            refitted to them minimising the sum of (distance / depth)^2, since
            stereo noise grows with depth squared. Every valid pixel in the
            outline counts in the results, inliers or not: its distance from
            the plane, its depth error (its depth less the depth where its ray
            meets the plane), and that error as disparity in frame pixels. On
            a surface seen at a slant, like the floor, a large depth error
            moves a point only a little off the plane. "wrong" is the share of
            valid pixels whose depth is off by more than WRONG of it, which
            on tiles is mostly the lattice matched a period or more away.
  angles    Between each pair of planes. The pool's walls and floor meet at
            90 degrees.
  pitch     The tile pitch in millimetres: the left frame is resampled onto
            the fitted plane at 1 mm per pixel, with axes along the seam it
            makes with another surface, and the grout lattice's period is read
            from the autocorrelation of 256 mm windows. Depth sets the plane,
            so a depth scale error shows up as the same error in the pitch.

    PYTHONPATH=~/svo-tools/pylib python3 scripts/depth/pool.py \\
        ~/svo-data/run_20261120_224007_repaired.svo2 --out /tmp/pool

Needs Go (to run api/cmd/zedframes), ffmpeg, numpy, opencv-contrib (for the
WLS disparity filter) and matplotlib. Everything goes in --out: the corrected
pair, its depth, results.json and pool.png.
"""

import argparse
import json
import subprocess
import sys
from dataclasses import dataclass, fields
from pathlib import Path
from typing import Any

import cv2
import matplotlib
import numpy as np
import numpy.typing as npt

matplotlib.use("Agg")
import matplotlib.pyplot as plt

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
sys.path.insert(0, str(REPO / "worker" / "src"))
from krill_worker import depth  # noqa: E402

Array = npt.NDArray[np.float64]
Mask = npt.NDArray[np.bool_]

# RANSAC keeps points this close to the plane, as a fraction of their depth.
INLIER = 0.02
HYPOTHESES = 2000
# A pixel whose depth is off by more than this fraction of it counts as wrong.
WRONG = 0.1
# The rectified plane's resolution, and the windows the pitch is read in.
MM_PER_PX = 1.0
WINDOW_MM = 256
# Pitches the first pass allows: pool mosaics from about half an inch to 6.
MIN_PITCH_MM, MAX_PITCH_MM = 15.0, 160.0
# A window counts when most of it is on the surface and its lattice is clear.
MIN_COVER = 0.9
MIN_PEAK = 0.15
COLORS = {"floor": "tab:orange", "left wall": "tab:green", "right wall": "tab:purple"}


@dataclass
class Plane:
    normal: Array
    offset: float

    def distance(self, p: Array) -> Array:
        """Signed distance of points p (N x 3) in metres, positive on the
        camera's side."""
        return np.asarray(p @ self.normal + self.offset)

    def depth_along(self, p: Array) -> Array:
        """The depth where the ray through each point meets the plane."""
        return np.asarray(-self.offset / ((p / p[:, 2:]) @ self.normal))


@dataclass
class Surface:
    name: str
    outline: npt.NDArray[np.uint8]
    points: Array
    plane: Plane
    signed: Array
    result: dict[str, Any]
    windows: list[dict[str, float]]


def extract(args: argparse.Namespace, out: Path) -> None:
    """Correct the pair with Krill's import code."""
    cmd = [
        "go",
        "run",
        "./cmd/zedframes",
        "-conf",
        str(Path(args.conf).expanduser().resolve()),
        "-fps",
        str(args.fps),
        f"-snell={str(args.snell).lower()}",
        "-n",
        str(args.n),
        "-water-focal-length",
        str(args.water_focal_length),
        "-out",
        str(out.resolve()),
        str(Path(args.recording).expanduser().resolve()),
        str(args.frame),
    ]
    res = subprocess.run(cmd, cwd=REPO / "api", check=True, capture_output=True, text=True)
    (out / "frames.json").write_text(res.stdout)


def to_corrected(raw: Array, camera: dict[str, Any]) -> Array:
    """Raw left-eye pixels (N x 2) in the corrected left frame, by the
    reverse of camera.json's recipe: undistort, bend from air into water,
    rotate, project."""
    eye, lens, snell = camera["left"], camera["left"]["raw"], camera["snell"]
    xd = (raw[:, 0] - lens["cx"]) / lens["fx"]
    yd = (raw[:, 1] - lens["cy"]) / lens["fy"]
    k1, k2, k3, p1, p2 = (lens[k] for k in ("k1", "k2", "k3", "p1", "p2"))
    x, y = xd.copy(), yd.copy()
    # OpenCV's fixed-point undistortion, run to convergence.
    for _ in range(100):
        r2 = x * x + y * y
        radial = 1 + k1 * r2 + k2 * r2**2 + k3 * r2**3
        x = (xd - 2 * p1 * x * y - p2 * (r2 + 2 * x * x)) / radial
        y = (yd - p1 * (r2 + 2 * y * y) - 2 * p2 * x * y) / radial
    if snell:
        tan_a = np.hypot(x, y)
        tan_w = np.tan(np.arcsin(np.sin(np.arctan(tan_a)) / snell["n"]))
        bend = np.where(tan_a > 0, tan_w / np.maximum(tan_a, 1e-12), 1 / snell["n"])
        x, y = x * bend, y * bend
    ray = np.column_stack([x, y, np.ones_like(x)]) @ np.reshape(eye["rotation"], (3, 3)).T
    return np.column_stack(
        [
            eye["fx"] * ray[:, 0] / ray[:, 2] + eye["cx"],
            eye["fy"] * ray[:, 1] / ray[:, 2] + eye["cy"],
        ]
    )


def outline(poly: list[list[float]], camera: dict[str, Any]) -> npt.NDArray[np.uint8]:
    """A raw-pixel polygon filled in the corrected left frame. Its edges are
    split every few pixels, since a straight raw edge bends when corrected."""
    pts = np.asarray(poly, np.float64)
    edges = [
        a + (b - a) * t[:, None]
        for a, b in zip(pts, np.roll(pts, -1, axis=0), strict=True)
        for t in [np.linspace(0, 1, max(2, int(np.linalg.norm(b - a) / 4)), endpoint=False)]
    ]
    corrected = to_corrected(np.vstack(edges), camera)
    mask = np.zeros((camera["height"], camera["width"]), np.uint8)
    cv2.fillPoly(mask, [np.rint(corrected).astype(np.int32)], 255)
    return mask


def back_project(mm: npt.NDArray[np.uint16], camera: dict[str, Any], scale: float) -> Array:
    """Each depth pixel's point in the left eye's frame in metres (H x W x 3),
    NaN where it has no depth."""
    left = camera["left"]
    h, w = mm.shape
    x = (np.arange(w) + 0.5) / scale - 0.5
    y = (np.arange(h) + 0.5) / scale - 0.5
    z = np.where(mm > 0, mm / 1000.0, np.nan)
    px = (x[None, :] - left["cx"]) / left["fx"] * z
    py = (y[:, None] - left["cy"]) / left["fy"] * z
    return np.dstack([px, py, z])


def fit_plane(p: Array, rng: np.random.Generator) -> tuple[Plane, Mask]:
    """A plane through points p and which of them are its inliers."""
    z = p[:, 2]
    sample = p[rng.choice(len(p), min(len(p), 20000), replace=False)]
    best, best_count = None, -1
    for _ in range(HYPOTHESES):
        a, b, c = sample[rng.choice(len(sample), 3, replace=False)]
        n = np.cross(b - a, c - a)
        norm = np.linalg.norm(n)
        if norm < 1e-9:
            continue
        n /= norm
        count = int((np.abs((sample - a) @ n) < INLIER * sample[:, 2]).sum())
        if count > best_count:
            best, best_count = Plane(n, -float(n @ a)), count
    if best is None:
        raise ValueError("no plane fits the surface's points")
    plane = best
    for _ in range(5):
        inliers = np.abs(plane.distance(p)) < INLIER * z
        plane = weighted_plane(p[inliers], 1 / z[inliers] ** 2)
    return plane, np.abs(plane.distance(p)) < INLIER * z


def weighted_plane(p: Array, w: Array) -> Plane:
    centre = (p * w[:, None]).sum(0) / w.sum()
    d = p - centre
    _, vecs = np.linalg.eigh((d * w[:, None]).T @ d)
    n = vecs[:, 0]
    # Face the camera, which sits at the origin.
    if n @ centre > 0:
        n = -n
    return Plane(n, -float(n @ centre))


def angle(a: Plane, b: Plane) -> float:
    """The angle between two planes, 0 to 90 degrees."""
    return float(np.degrees(np.arccos(min(1.0, abs(float(a.normal @ b.normal))))))


def stats(v: Array, unit: float = 1.0) -> dict[str, float]:
    return {"median": float(np.median(v)) * unit, "p90": float(np.percentile(v, 90)) * unit}


def rectify(
    gray: npt.NDArray[np.uint8], s: Surface, camera: dict[str, Any], along: Array
) -> tuple[Array, Mask, Array]:
    """The left frame resampled onto the surface's plane at MM_PER_PX, with
    axis u along `along` and v across it, which of its pixels fall in the
    outline, and each pixel's distance from the camera in metres."""
    n = s.plane.normal
    u_axis = along - (along @ n) * n
    u_axis /= np.linalg.norm(u_axis)
    v_axis = np.cross(n, u_axis)
    origin = -s.plane.offset * n
    uv = (s.points - origin) @ np.stack([u_axis, v_axis]).T
    lo, hi = np.percentile(uv, 0.5, axis=0), np.percentile(uv, 99.5, axis=0)
    step = MM_PER_PX / 1000
    us = np.arange(lo[0], hi[0], step)
    vs = np.arange(lo[1], hi[1], step)
    world = origin + us[None, :, None] * u_axis + vs[:, None, None] * v_axis
    left = camera["left"]
    z = world[..., 2]
    with np.errstate(invalid="ignore", divide="ignore"):
        map_x = (left["fx"] * world[..., 0] / z + left["cx"]).astype(np.float32)
        map_y = (left["fy"] * world[..., 1] / z + left["cy"]).astype(np.float32)
    map_x[z <= 0] = -1
    img = cv2.remap(gray, map_x, map_y, cv2.INTER_LINEAR, borderValue=0).astype(np.float64)
    inside = cv2.remap(s.outline, map_x, map_y, cv2.INTER_NEAREST, borderValue=0) > 0
    return img, inside, np.linalg.norm(world, axis=2)


def lattice(window: Array, along_u: bool, lo_mm: float, hi_mm: float) -> tuple[float, float] | None:
    """The lattice's period along one axis of a window, between lo_mm and
    hi_mm, in pixels, and the autocorrelation's height there."""
    size = window.shape[0]
    hp = window - cv2.GaussianBlur(window, (0, 0), 10 / MM_PER_PX)
    hann = np.outer(np.hanning(size), np.hanning(size))
    f = np.fft.fft2(hp * hann, s=(2 * size, 2 * size))
    ac = np.fft.fftshift(np.fft.ifft2(np.abs(f) ** 2).real)
    c = size
    ac /= ac[c, c]
    lags = np.arange(-c, c)
    ly, lx = np.meshgrid(lags, lags, indexing="ij")
    ax, perp = (lx, ly) if along_u else (ly, lx)
    r = np.hypot(lx, ly)
    # Within 20 degrees of the axis, since the axes come from fitted planes.
    cone = (ax > 0) & (np.abs(perp) <= np.tan(np.radians(20)) * ax)
    search = cone & (r >= lo_mm / MM_PER_PX) & (r <= hi_mm / MM_PER_PX)
    if not search.any():
        return None
    py, px = np.unravel_index(np.argmax(np.where(search, ac, -np.inf)), ac.shape)
    height = float(ac[py, px])
    if height < MIN_PEAK:
        return None
    # Refine on the farthest whole multiple of the period a third of the way
    # across the window, where a sub-pixel error costs least.
    period = np.array([py - c, px - c], np.float64)
    mult = max(1, int((size / 3) // np.linalg.norm(period)))
    y0, x0 = np.rint(period * mult).astype(int) + c
    patch = ac[y0 - 2 : y0 + 3, x0 - 2 : x0 + 3]
    dy, dx = np.unravel_index(np.argmax(patch), patch.shape)
    y0, x0 = y0 - 2 + dy, x0 - 2 + dx
    peak = ac[y0, x0]
    if max(ac[y0 - 1, x0], ac[y0 + 1, x0], ac[y0, x0 - 1], ac[y0, x0 + 1]) > peak:
        return None
    sub = np.array(
        [
            _vertex(ac[y0 - 1, x0], ac[y0, x0], ac[y0 + 1, x0]),
            _vertex(ac[y0, x0 - 1], ac[y0, x0], ac[y0, x0 + 1]),
        ]
    )
    vec = (np.array([y0, x0], np.float64) + sub - c) / mult
    return float(np.linalg.norm(vec)), height


def _vertex(a: float, b: float, c: float) -> float:
    """The offset of the peak of a parabola through three samples, the middle
    one highest."""
    d = a - 2 * b + c
    return 0.0 if d >= 0 else 0.5 * (a - c) / d


def pitch(img: Array, inside: Mask, dist: Array) -> list[dict[str, float]]:
    """The tile pitch in each window of the rectified surface that lies on it.

    A first pass looks for the lattice anywhere from MIN_PITCH_MM to
    MAX_PITCH_MM. Where a lane line or caustics hide the first period it can
    lock onto twice or half of it, so the second pass looks within 20% of the
    first pass's median."""
    size = int(WINDOW_MM / MM_PER_PX)
    stride = size // 2
    h, w = img.shape
    windows = [
        (y, x)
        for y in range(0, h - size + 1, stride)
        for x in range(0, w - size + 1, stride)
        if inside[y : y + size, x : x + size].mean() >= MIN_COVER
    ]
    first = [
        got[0]
        for y, x in windows
        for along_u in (True, False)
        if (got := lattice(img[y : y + size, x : x + size], along_u, MIN_PITCH_MM, MAX_PITCH_MM))
    ]
    if not first:
        return []
    guess = float(np.median(first)) * MM_PER_PX
    out = []
    for y, x in windows:
        win = img[y : y + size, x : x + size]
        row = {"distance_m": float(dist[y + size // 2, x + size // 2])}
        for axis, along_u in (("u", True), ("v", False)):
            got = lattice(win, along_u, guess / 1.2, guess * 1.2)
            if got is not None:
                row[f"pitch_{axis}_mm"] = got[0] * MM_PER_PX
        out.append(row)
    return out


def summarise_pitch(windows: list[dict[str, float]], tile_mm: float) -> dict[str, Any]:
    out: dict[str, Any] = {"windows": len(windows)}
    for axis in ("u", "v"):
        v = np.array([w[f"pitch_{axis}_mm"] for w in windows if f"pitch_{axis}_mm" in w])
        if len(v):
            q1, med, q3 = np.percentile(v, [25, 50, 75])
            out[axis] = {
                "n": len(v),
                "median_mm": float(med),
                "iqr_mm": [float(q1), float(q3)],
                "scale": float(med / tile_mm),
            }
    return out


def measure(args: argparse.Namespace) -> tuple[dict[str, Any], list[Surface], dict[str, Any]]:
    regions = json.loads(Path(args.regions).read_text())
    frame = regions["frame"] if args.frame is None else args.frame
    fps = regions["fps"] if args.fps is None else args.fps
    args.frame, args.fps = frame, fps
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    if not args.reuse:
        extract(args, out)
    recording_frame = json.loads((out / "frames.json").read_text())["frames"][0]["recording_frame"]
    camera = json.loads((out / "camera.json").read_text())
    name = f"{frame:06d}.jpg"
    left = cv2.imread(str(out / "left" / name))
    right = cv2.imread(str(out / "right" / name))
    settings = depth.Settings(**json.loads(args.settings))
    fx, baseline = camera["left"]["fx"], camera["baseline_m"]
    mm, flags, _ = depth.compute(left, right, fx, baseline, settings)
    cv2.imwrite(str(out / "depth.png"), mm)
    cv2.imwrite(str(out / "depth-mask.png"), flags)
    pts = back_project(mm, camera, settings.scale)
    valid = flags == 0
    h, w = mm.shape
    gray = cv2.cvtColor(left, cv2.COLOR_BGR2GRAY)

    rng = np.random.default_rng(0)
    surfaces: dict[str, Surface] = {}
    for sname, poly in regions["surfaces"].items():
        full = outline(poly, camera)
        inside = cv2.resize(full, (w, h), interpolation=cv2.INTER_NEAREST) > 0
        p = pts[inside & valid]
        plane, inliers = fit_plane(p, rng)
        signed = plane.distance(p)
        on_plane = plane.depth_along(p)
        err = np.abs(p[:, 2] - on_plane)
        disparity_err = np.abs(fx * baseline / p[:, 2] - fx * baseline / on_plane)
        surfaces[sname] = Surface(
            sname,
            full,
            p,
            plane,
            signed,
            {
                "pixels": int(inside.sum()),
                "valid": float(len(p) / inside.sum()),
                "inliers": float(inliers.mean()),
                "depth_m": {
                    "p1": float(np.percentile(p[:, 2], 1)),
                    "p99": float(np.percentile(p[:, 2], 99)),
                },
                "distance_mm": stats(np.abs(signed), 1000),
                "depth_error_mm": stats(err, 1000),
                "depth_error_pct": stats(err / on_plane, 100),
                "wrong": float((err > WRONG * on_plane).mean()),
                "disparity_error_px": stats(disparity_err),
                "plane": {"normal": plane.normal.tolist(), "offset_m": plane.offset},
            },
            [],
        )

    names = list(surfaces)
    angles = {
        f"{a} / {b}": angle(surfaces[a].plane, surfaces[b].plane)
        for i, a in enumerate(names)
        for b in names[i + 1 :]
    }
    for sname, other in regions.get("tile_axes", {}).items():
        s = surfaces[sname]
        along = np.cross(s.plane.normal, surfaces[other].plane.normal)
        s.windows = pitch(*rectify(gray, s, camera, along))
        s.result["pitch"] = summarise_pitch(s.windows, args.tile_mm) | {
            "axes": f"u along the seam with the {other}, v across it"
        }

    pairs = np.array(
        [
            (w["distance_m"], w[k])
            for s in surfaces.values()
            for w in s.windows
            for k in ("pitch_u_mm", "pitch_v_mm")
            if k in w
        ]
    )
    tile: dict[str, Any] = {"assumed_mm": args.tile_mm}
    if len(pairs):
        measured = float(np.median(pairs[:, 1]))
        keep = np.abs(pairs[:, 1] / measured - 1) < 0.1
        slope = np.polyfit(pairs[keep, 0], pairs[keep, 1], 1)[0]
        tile |= {
            "measured_mm": measured,
            "scale": measured / args.tile_mm,
            "windows": len(pairs),
            "change_pct_per_m": float(100 * slope / measured),
        }
    result = {
        "recording": Path(args.recording).name,
        "frame": frame,
        "fps": fps,
        "recording_frame": recording_frame,
        "regions": Path(args.regions).name,
        "camera": {
            "conf": Path(args.conf).name,
            "snell": camera["snell"],
            "rectified": camera["rectified"],
            "focal_length": fx,
            "cx": camera["left"]["cx"],
            "cy": camera["left"]["cy"],
            "baseline_m": baseline,
        },
        "depth_settings": {f.name: getattr(settings, f.name) for f in fields(settings)},
        "frame_valid": float(valid.mean()),
        "surfaces": {k: s.result for k, s in surfaces.items()},
        "angles_deg": angles,
        "tile": tile,
    }
    images = {"left": left, "mm": mm, "valid": valid, "camera": camera}
    return result, list(surfaces.values()), images


def seam(a: Plane, b: Plane, camera: dict[str, Any]) -> Array:
    """Where two planes meet, in the corrected left frame."""
    d = np.cross(a.normal, b.normal)
    p0 = np.linalg.solve(np.stack([a.normal, b.normal, d]), [-a.offset, -b.offset, 0])
    t = np.linspace(-10, 10, 4001)
    p = p0 + t[:, None] * d / np.linalg.norm(d)
    p = p[p[:, 2] > 0.05]
    eye = camera["left"]
    return np.column_stack(
        [eye["fx"] * p[:, 0] / p[:, 2] + eye["cx"], eye["fy"] * p[:, 1] / p[:, 2] + eye["cy"]]
    )


def figure(
    path: Path, result: dict[str, Any], surfaces: list[Surface], images: dict[str, Any]
) -> None:
    left, mm, valid, camera = images["left"], images["mm"], images["valid"], images["camera"]
    h, w = mm.shape
    fh, fw = left.shape[:2]
    fig, axs = plt.subplots(2, 2, figsize=(16, 10.5))

    ax = axs[0, 0]
    ax.imshow(cv2.cvtColor(left, cv2.COLOR_BGR2RGB))
    for s in surfaces:
        contours, _ = cv2.findContours(s.outline, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_SIMPLE)
        c = max(contours, key=len)[:, 0]
        ax.plot(*np.vstack([c, c[:1]]).T, color=COLORS.get(s.name, "w"), lw=2)
        x, y = c.mean(0)
        ax.text(
            x,
            y,
            s.name,
            color="w",
            ha="center",
            fontsize=12,
            bbox={"facecolor": COLORS.get(s.name, "k"), "alpha": 0.7},
        )
    for i, a in enumerate(surfaces):
        for b in surfaces[i + 1 :]:
            line = seam(a.plane, b.plane, camera)
            ax.plot(line[:, 0], line[:, 1], "w--", lw=1.2)
    ax.set_xlim(0, fw)
    ax.set_ylim(fh, 0)
    ax.set_title(
        f"{result['recording']} frame {result['frame']} at {result['fps']:g} fps "
        f"(recording frame {result['recording_frame']})\nregions, and where the fitted planes "
        "meet (dashed)",
        fontsize=10,
    )
    ax.axis("off")

    ax = axs[0, 1]
    im = ax.imshow(np.where(valid, mm / 1000.0, np.nan), cmap="turbo", vmin=0.3, vmax=4)
    fig.colorbar(im, ax=ax, fraction=0.03, label="depth Z (m), invalid blank")
    ax.set_title(f"depth as Krill stores it, {100 * result['frame_valid']:.1f}% valid")
    ax.axis("off")

    ax = axs[1, 0]
    res = np.full((h, w), np.nan)
    for s in surfaces:
        sel = (cv2.resize(s.outline, (w, h), interpolation=cv2.INTER_NEAREST) > 0) & valid
        res[sel] = s.signed * 1000
    ax.imshow(cv2.cvtColor(left, cv2.COLOR_BGR2GRAY), cmap="gray", extent=(0, w, h, 0))
    im = ax.imshow(res, cmap="RdBu", vmin=-50, vmax=50)
    fig.colorbar(im, ax=ax, fraction=0.03, label="distance from plane (mm), + toward camera")
    lines = [
        f"{n}: median {s['distance_mm']['median']:.1f} mm, p90 {s['distance_mm']['p90']:.1f} mm;"
        f" depth error median {s['depth_error_pct']['median']:.2f}%,"
        f" p90 {s['depth_error_pct']['p90']:.2f}%"
        for n, s in result["surfaces"].items()
    ]
    ax.set_title("distance from the fitted plane\n" + "\n".join(lines), fontsize=9)
    ax.axis("off")

    ax = axs[1, 1]
    tile = result["tile"]
    for s in surfaces:
        for axis, marker in (("u", "o"), ("v", "x")):
            pts = [
                (wd["distance_m"], wd[f"pitch_{axis}_mm"])
                for wd in s.windows
                if f"pitch_{axis}_mm" in wd
            ]
            if pts:
                xs, ys = zip(*pts, strict=True)
                ax.scatter(
                    xs,
                    ys,
                    marker=marker,
                    color=COLORS.get(s.name, "k"),
                    label=f"{s.name}, {axis}",
                    alpha=0.7,
                )
    ax.axhline(tile["assumed_mm"], color="k", ls="--", label=f"assumed {tile['assumed_mm']:g} mm")
    ax.set_xlabel("distance from camera (m)")
    ax.set_ylabel("tile pitch (mm)")
    ax.legend(fontsize=9)
    if "measured_mm" in tile:
        ax.set_title(
            f"tile pitch per {WINDOW_MM} mm window: median {tile['measured_mm']:.2f} mm, "
            f"x{tile['scale']:.3f} of assumed"
        )
    angles = ", ".join(f"{k} {v:.1f}°" for k, v in result["angles_deg"].items())
    fig.suptitle(f"angles between planes: {angles}", fontsize=12)
    fig.tight_layout()
    fig.savefig(path, dpi=80)
    plt.close(fig)


def main() -> None:
    ap = argparse.ArgumentParser(description=(__doc__ or "").split("\n\n")[0])
    ap.add_argument("recording", help="the ZED SVO2 recording")
    ap.add_argument("--regions", default=str(HERE / "corner.json"))
    ap.add_argument("--frame", type=int, help="video frame (default: the regions file's)")
    ap.add_argument("--fps", type=float, help="import rate it's numbered at (default: regions')")
    ap.add_argument("--conf", default="~/svo-calib/SN59343135.conf")
    ap.add_argument("--snell", action=argparse.BooleanOptionalAction, default=True)
    ap.add_argument("--n", type=float, default=1.333)
    ap.add_argument("--water-focal-length", type=float, default=0)
    ap.add_argument(
        "--settings",
        default="{}",
        help="JSON overriding krill_worker.depth.Settings, e.g. '{\"wls_lambda\": 4000}'",
    )
    ap.add_argument("--tile-mm", type=float, default=25.4, help="the real tile pitch (README.md)")
    ap.add_argument("--out", required=True)
    ap.add_argument(
        "--reuse", action="store_true", help="reuse the pair an earlier run left in --out"
    )
    args = ap.parse_args()

    result, surfaces, images = measure(args)
    out = Path(args.out)
    (out / "results.json").write_text(json.dumps(result, indent=2) + "\n")
    figure(out / "pool.png", result, surfaces, images)
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
