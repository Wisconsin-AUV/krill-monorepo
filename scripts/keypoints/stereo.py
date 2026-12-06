"""Spike: track a sheet's corners in 3D from the ZED's two eyes, and score
it against zed.py's 2D tracking on the same tracks.

Each track starts, like zed.py, from its first posed box and nothing later.
The sheet is a rectangle of a fixed size in metres; its pose (rotation and
position in the corrected left camera) is followed frame to frame, and its
four corners and center are projected back into the left eye every frame,
including the ones out of view or hidden.

    first box   each posed corner's disparity is read off a plane fitted to
                the disparities of features inside the sheet (matched along
                their row in the corrected right eye, sub-pixel), the corners
                are lifted to 3D, the size is measured from them (--size
                first) and the rectangle's pose fitted to them
    each frame  features on the sheet are followed in the left eye (LK, both
                ways) and matched along their row in the right eye; ones
                whose depth disagrees with the sheet by over 3 px of
                disparity are dropped (rope, pole, what's behind); the pose
                is fitted to the features' left positions and disparities
                and to SAM's mask outline (zed.py's cached masks), robustly
    features    new ones are taken inside the projected sheet when fewer
                than 60 are left, placed on its plane at the current pose

Scores are zed.py's (farthest keypoint per box in video px, median and p90
interpolated as the check does), and with --baseline (zed.py --json) the
2D tracker's are printed beside them on the same boxes, over the keypoints
both placed. Projected corners outside the frame count as unlabeled.

--corners instead reports how far each posed corner's own row match lands
from the sheet's plane: a corner patch on a blank margin is mostly what's
behind the sheet, so it's biased toward the background's disparity.

Frames are read as the bucket holds them: --frames/videos/<id>/frames for
the left eye and --right/videos/<id>/right for the right, both corrected by
the import (SW-34) with camera.json.
"""

import argparse
import itertools
import json
import math
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import cv2
import numpy as np
import numpy.typing as npt
from scipy.optimize import least_squares

Array = npt.NDArray[np.float64]

FEATURES = 60
MAX_DISPARITY = 240
OFF_SHEET = 3.0
SD_PX, SD_DISPARITY, SD_OUTLINE = 1.5, 0.7, 3.0


@dataclass
class Camera:
    f: float
    cx: float
    cy: float
    baseline: float

    def lift(self, uv: Array, d: Array) -> Array:
        z = self.f * self.baseline / d
        return np.stack(
            [(uv[:, 0] - self.cx) * z / self.f, (uv[:, 1] - self.cy) * z / self.f, z], -1
        )

    def project(self, x: Array) -> Array:
        return np.stack(
            [self.f * x[:, 0] / x[:, 2] + self.cx, self.f * x[:, 1] / x[:, 2] + self.cy], -1
        )

    def disparity(self, x: Array) -> Array:
        return np.asarray(self.f * self.baseline / x[:, 2])


def camera(path: Path) -> Camera:
    c = json.loads(path.read_text())
    if not c["rectified"]:
        raise SystemExit("camera.json says the frames aren't a rectified pair")
    return Camera(c["left"]["fx"], c["left"]["cx"], c["left"]["cy"], c["baseline_m"])


def gray(path: Path) -> npt.NDArray[np.float32]:
    im = cv2.imread(str(path), cv2.IMREAD_GRAYSCALE)
    if im is None:
        raise SystemExit(f"no frame at {path}")
    return np.asarray(im, np.float32)


def row_match(left: Any, right: Any, p: Array, half: int) -> tuple[float, float]:
    """Disparity of left point p along its row in the right eye, sub-pixel by
    a parabola through the best normalized correlation, and that score."""
    n = 2 * half + 1
    tpl = cv2.getRectSubPix(left, (n, n), (float(p[0]), float(p[1])))
    strip = cv2.getRectSubPix(
        right, (n + MAX_DISPARITY, n), (float(p[0]) - MAX_DISPARITY / 2, float(p[1]))
    )
    s = np.nan_to_num(cv2.matchTemplate(strip, tpl, cv2.TM_CCOEFF_NORMED)[0], nan=-1.0).astype(
        np.float64
    )
    k = int(np.argmax(s))
    off = 0.0
    if 0 < k < len(s) - 1:
        den = s[k - 1] - 2 * s[k] + s[k + 1]
        if den < 0:
            off = 0.5 * (s[k - 1] - s[k + 1]) / den
    return MAX_DISPARITY - (k + off), float(s[k])


def sheet_plane(left: Any, right: Any, quad: Array) -> Array | None:
    """Disparity as a u + b v + c over the sheet, from features inside it."""
    mid = quad.mean(0)
    m = np.zeros(left.shape, np.uint8)
    cv2.fillPoly(m, [np.round(mid + 0.8 * (quad - mid)).astype(np.int32)], (255,))
    found = cv2.goodFeaturesToTrack(left.astype(np.uint8), 150, 0.01, 6, mask=m)
    if found is None:
        return None
    g: Array = np.asarray(found, np.float64).reshape(-1, 2)
    ds = np.array([row_match(left, right, p, 7) for p in g])
    ok = ds[:, 1] > 0.85
    a, d = np.c_[g, np.ones(len(g))][ok], ds[ok, 0]
    for _ in range(3):
        if len(d) < 8:
            return None
        coef = np.linalg.lstsq(a, d, rcond=None)[0]
        r = np.abs(a @ coef - d)
        keep = r < max(0.7, 3 * float(np.median(r)))
        a, d = a[keep], d[keep]
    return np.asarray(np.linalg.lstsq(a, d, rcond=None)[0])


def rectangle(w: float, h: float) -> Array:
    return np.array(
        [[-w / 2, -h / 2, 0], [w / 2, -h / 2, 0], [w / 2, h / 2, 0], [-w / 2, h / 2, 0], [0, 0, 0]]
    )


def to_camera(pose: Array, p: Array) -> Array:
    r = cv2.Rodrigues(pose[:3])[0]
    return np.asarray(p @ r.T + pose[3:6])


def kabsch(a: Array, b: Array) -> Array:
    """Pose taking points a to b."""
    ca, cb = a.mean(0), b.mean(0)
    u, _, vt = np.linalg.svd((a - ca).T @ (b - cb))
    r = vt.T @ np.diag([1, 1, np.sign(np.linalg.det(vt.T @ u.T))]) @ u.T
    return np.concatenate([cv2.Rodrigues(r)[0].ravel(), cb - r @ ca])


def to_segments(p: Array, quad: Array) -> Array:
    best = np.full(len(p), np.inf)
    for a, b in zip(quad, np.roll(quad, -1, 0), strict=True):
        t = b - a
        s = np.clip(((p - a) @ t) / (t @ t), 0, 1)
        best = np.minimum(best, np.linalg.norm(p - (a + s[:, None] * t), axis=1))
    return best


def outline(mask: npt.NDArray[np.bool_], size: tuple[int, int]) -> Array | None:
    """Points along the mask's outline in video px, leaving out the frame's edge."""
    h, w = mask.shape
    cs, _ = cv2.findContours(mask.astype(np.uint8), cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
    if not cs:
        return None
    c = max(cs, key=cv2.contourArea).reshape(-1, 2).astype(np.float64)
    c = c[(c[:, 0] > 2) & (c[:, 1] > 2) & (c[:, 0] < w - 3) & (c[:, 1] < h - 3)][::6]
    return np.asarray((c + 0.5) * np.array([size[0] / w, size[1] / h]) - 0.5)


def masks(path: Path) -> dict[int, npt.NDArray[np.bool_]]:
    out = {}
    with np.load(path) as data:
        h, w = data["shape"]
        for name in data.files:
            if name.startswith("m:") and ":" not in name[2:]:
                out[int(name[2:])] = np.unpackbits(data[name])[: h * w].reshape(h, w).astype(bool)
    return out


@dataclass
class Fit:
    cam: Camera
    model: Array
    stereo: bool

    def solve(
        self,
        pose: Array,
        points: Array | None = None,
        uv: Array | None = None,
        d: Array | None = None,
        edge: Array | None = None,
    ) -> Array:
        def residuals(x: Array) -> Array:
            r = [np.zeros(0)]
            if points is not None and uv is not None:
                xc = to_camera(x, points)
                r.append(((self.cam.project(xc) - uv) / SD_PX).ravel())
                if d is not None and self.stereo:
                    r.append((self.cam.disparity(xc) - d) / SD_DISPARITY)
            if edge is not None:
                r.append(
                    to_segments(edge, self.cam.project(to_camera(x, self.model[:4]))) / SD_OUTLINE
                )
            return np.concatenate(r)

        return np.asarray(least_squares(residuals, pose, loss="huber", f_scale=2.0).x)


def follow(
    spec: dict[str, Any],
    corners: list[int],
    center: int | None,
    cam: Camera,
    frames: Path,
    right: Path,
    mask_of: dict[int, npt.NDArray[np.bool_]],
    size: tuple[float, float] | None,
    stereo: bool,
) -> tuple[dict[int, Array], tuple[float, float]]:
    """Each frame's projected corners (and center) in video px."""
    first, last = spec["frames"]
    video = spec["video"]
    w, h = spec["size"]

    def load(i: int) -> tuple[Any, Any]:
        return (
            gray(frames / f"videos/{video}/frames/{i:06d}.jpg"),
            gray(right / f"videos/{video}/right/{i:06d}.jpg"),
        )

    posed = spec["keypoints"][str(first)]
    idx = [k for k, c in enumerate(corners) if posed[c] is not None]
    if len(idx) < 3:
        raise SystemExit("the first box needs three corners posed")
    uv = np.array([[posed[corners[k]][0] * w, posed[corners[k]][1] * h] for k in idx])
    left, rgt = load(first)
    plane = sheet_plane(left, rgt, uv)
    if plane is None:
        raise SystemExit("too few features on the first box's sheet to fit its plane")
    d = np.c_[uv, np.ones(len(uv))] @ plane
    x3 = cam.lift(uv, d)
    if size is None:
        at = dict(zip(idx, x3, strict=True))

        def side(pairs: list[tuple[int, int]]) -> float:
            return float(
                np.mean([np.linalg.norm(at[a] - at[b]) for a, b in pairs if a in at and b in at])
            )

        size = side([(0, 1), (3, 2)]), side([(0, 3), (1, 2)])
    fit = Fit(cam, rectangle(*size), stereo)
    pose = Fit(cam, fit.model, True).solve(kabsch(fit.model[idx], x3), fit.model[idx], uv, d)

    out: dict[int, Array] = {}
    pts = np.zeros((0, 3))
    feats = np.zeros((0, 2))
    prev = left.astype(np.uint8)
    for i in range(first, last + 1):
        if i > first:
            left, rgt = load(i)
            cur = left.astype(np.uint8)
            if len(feats):
                p = feats.reshape(-1, 1, 2).astype(np.float32)
                q, st, _ = cv2.calcOpticalFlowPyrLK(
                    prev, cur, p, np.empty_like(p), winSize=(21, 21), maxLevel=4
                )
                back, st2, _ = cv2.calcOpticalFlowPyrLK(
                    cur, prev, q, np.empty_like(q), winSize=(21, 21), maxLevel=4
                )
                ok = (
                    (st.ravel() == 1)
                    & (st2.ravel() == 1)
                    & (np.linalg.norm((back - p).reshape(-1, 2), axis=1) < 1)
                )
                pts, feats = pts[ok], q.reshape(-1, 2)[ok].astype(np.float64)
            d = None
            if len(feats) >= 6:
                moved = fit.solve(pose, pts, feats)
                xc = to_camera(moved, pts)
                keep = np.linalg.norm(cam.project(xc) - feats, axis=1) < 4
                if stereo:
                    d = np.array([row_match(left, rgt, p, 7)[0] for p in feats])
                    keep &= np.abs(d - cam.disparity(xc)) < OFF_SHEET
                if keep.sum() >= 6:
                    pts, feats = pts[keep], feats[keep]
                    d = None if d is None else d[keep]
                pose = moved
            sam = mask_of.get(i)
            edge = None if sam is None else outline(sam, (w, h))
            enough = len(feats) >= 6
            pose = fit.solve(
                pose,
                pts if enough else None,
                feats if enough else None,
                d if enough else None,
                edge,
            )
        quad = cam.project(to_camera(pose, fit.model[:4]))
        if len(feats) < FEATURES:
            room = np.zeros(left.shape, np.uint8)
            mid = quad.mean(0)
            cv2.fillPoly(room, [np.round(mid + 0.85 * (quad - mid)).astype(np.int32)], (255,))
            for f in feats:
                cv2.circle(room, (int(f[0]), int(f[1])), 8, (0,), -1)
            found = cv2.goodFeaturesToTrack(left.astype(np.uint8), 80, 0.01, 8, mask=room)
            if found is not None:
                new: Array = np.asarray(found, np.float64).reshape(-1, 2)
                pts = np.vstack([pts, on_plane(cam, pose, new)])
                feats = np.vstack([feats, new])
        prev = left.astype(np.uint8)
        placed = cam.project(to_camera(pose, fit.model))
        out[i] = placed if center is not None else placed[:4]
    return out, size


def on_plane(cam: Camera, pose: Array, uv: Array) -> Array:
    """The sheet's coordinates where the left eye's rays through uv meet it."""
    r = cv2.Rodrigues(pose[:3])[0]
    n, t = r[:, 2], pose[3:6]
    rays = np.stack(
        [(uv[:, 0] - cam.cx) / cam.f, (uv[:, 1] - cam.cy) / cam.f, np.ones(len(uv))], -1
    )
    hit = rays * ((n @ t) / (rays @ n))[:, None]
    return np.asarray((hit - t) @ r)


def median_p90(vals: list[float]) -> tuple[float, float]:
    """As the check computes them, interpolating between neighbors."""
    if not vals:
        return 0.0, 0.0
    s = sorted(vals)

    def at(p: float) -> float:
        r = p * (len(s) - 1)
        lo = int(r)
        return s[lo] if lo + 1 >= len(s) else s[lo] + (r - lo) * (s[lo + 1] - s[lo])

    return at(0.5), at(0.9)


def turns(gyro: dict[str, Any], rate: float, pad: int) -> set[int]:
    fast = [gyro["from"] + i for i, r in enumerate(gyro["deg_s"]) if r >= rate]
    out: set[int] = set()
    for a, b in itertools.pairwise(fast):
        if b - a <= pad + 1:
            out.update(range(a, b + 1))
    for f in fast:
        out.update(range(f - pad, f + pad + 1))
    return out


Points = list[tuple[float, float] | None]


@dataclass
class Box:
    track: str
    idx: int
    turn: bool
    posed: Points
    stereo: Points
    flat: Points | None


def errors(posed: Points, placed: Points, only: Points | None = None) -> dict[int, float]:
    out = {}
    for k, (a, b) in enumerate(zip(posed, placed, strict=True)):
        if a is None or b is None or (only is not None and only[k] is None):
            continue
        out[k] = math.hypot(a[0] - b[0], a[1] - b[1])
    return out


def report(label: str, boxes: list[Box], names: list[str]) -> list[str]:
    lines = []
    rows: list[tuple[str, Any]] = [("stereo", lambda b: errors(b.posed, b.stereo))]
    if all(b.flat is not None for b in boxes):
        rows = [
            ("2D", lambda b: errors(b.posed, b.flat)),
            ("stereo", lambda b: errors(b.posed, b.stereo)),
            ("stereo, 2D's", lambda b: errors(b.posed, b.stereo, b.flat)),
        ]
    for what, err in rows:
        per: list[list[float]] = [[] for _ in names]
        worst = []
        for b in boxes:
            e = err(b)
            for k, v in e.items():
                per[k].append(v)
            if e:
                worst.append(max(e.values()))
        med, p90 = median_p90(worst)
        pooled = median_p90([v for k in range(4) for v in per[k]])
        cols = f"corners {pooled[0]:.1f}/{pooled[1]:.1f}  " + "  ".join(
            f"{n} {median_p90(v)[0]:.1f}/{median_p90(v)[1]:.1f} ({len(v)})"
            for n, v in zip(names, per, strict=True)
            if v
        )
        head = f"{label:12} {what:13} boxes {len(worst):2d}  median {med:5.1f}  p90 {p90:5.1f}"
        lines.append(f"{head}   {cols}")
    return lines


def unit(points: list[Any], w: int, h: int, keep: list[int]) -> Points:
    out: Points = []
    for k in keep:
        p = points[k]
        if p is None or (len(p) > 2 and p[2] <= 0):
            out.append(None)
        else:
            out.append((p[0] * w, p[1] * h))
    return out


def inside(p: Array, w: int, h: int) -> tuple[float, float] | None:
    return (float(p[0]), float(p[1])) if 0 <= p[0] < w and 0 <= p[1] < h else None


def draw(path: Path, frames: Path, video: int, idx: int, box: Box, names: list[str]) -> None:
    im = cv2.imread(str(frames / f"videos/{video}/frames/{idx:06d}.jpg"))
    for pts, color, width in (
        (box.flat, (255, 128, 0), 2),
        (box.stereo, (0, 0, 255), 2),
        (box.posed, (0, 255, 0), 1),
    ):
        if pts is None:
            continue
        for a, b in zip(pts[:4], pts[1:4] + pts[:1], strict=True):
            if a is not None and b is not None:
                cv2.line(
                    im,
                    (round(a[0]), round(a[1])),
                    (round(b[0]), round(b[1])),
                    color,
                    width,
                    cv2.LINE_AA,
                )
        for p in pts:
            if p is not None:
                cv2.circle(im, (round(p[0]), round(p[1])), 7, color, width, cv2.LINE_AA)
    cv2.putText(im, f"{box.track} {idx}", (24, 56), cv2.FONT_HERSHEY_SIMPLEX, 1.6, (0, 255, 255), 3)
    cv2.imwrite(str(path), im, [cv2.IMWRITE_JPEG_QUALITY, 88])


def corner_bias(spec: dict[str, Any], corners: list[int], frames: Path, right: Path) -> None:
    for name, t in spec["tracks"].items():
        w, h = t["size"]
        gaps = []
        for idx, posed in t["keypoints"].items():
            if any(posed[c] is None for c in corners):
                continue
            left = gray(frames / f"videos/{t['video']}/frames/{int(idx):06d}.jpg")
            rgt = gray(right / f"videos/{t['video']}/right/{int(idx):06d}.jpg")
            quad = np.array([[posed[c][0] * w, posed[c][1] * h] for c in corners])
            plane = sheet_plane(left, rgt, quad)
            if plane is None:
                continue
            for p in quad:
                gaps.append(row_match(left, rgt, p, 12)[0] - float(np.array([*p, 1]) @ plane))
        g = np.array(gaps)
        print(
            f"{name:12} corners {len(g):3d}  corner minus plane disparity: "
            f"median {np.median(g):+.2f} px, "
            f"|.| median {np.median(np.abs(g)):.2f} p90 {np.percentile(np.abs(g), 90):.2f}, "
            f"below the plane {100 * np.mean(g < 0):.0f}%"
        )


def main() -> None:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--tracks", type=Path, required=True, help="zed.json")
    p.add_argument("--frames", type=Path, required=True, help="left frames laid out as the bucket")
    p.add_argument(
        "--right", type=Path, help="right frames laid out as the bucket (default --frames)"
    )
    p.add_argument("--camera", type=Path, required=True, help="the import's camera.json")
    p.add_argument(
        "--cache", type=Path, help="zed.py's SAM masks; without it the outline isn't used"
    )
    p.add_argument(
        "--baseline", type=Path, help="zed.py --json output, to compare on the same boxes"
    )
    p.add_argument("--size", default="first", help="'first' (stereo, first box) or W,H in metres")
    p.add_argument("--mono", action="store_true", help="no disparities after the first box")
    p.add_argument("--turn", type=float, default=30.0)
    p.add_argument("--pad", type=int, default=2)
    p.add_argument("--only", action="append", help="just this track; repeatable")
    p.add_argument("--overlays", type=Path, help="write each posed box's frame here")
    p.add_argument("--corners", action="store_true", help="report the corners' own row matches")
    args = p.parse_args()

    spec = json.loads(args.tracks.read_text())
    right = args.right or args.frames
    lt = next(iter(spec["label_types"].values()))
    quad = lt["quads"][0]
    corners, center = list(quad["corners"]), quad.get("center")
    keep = corners + ([center] if center is not None else [])
    names = [lt["keypoints"][k] for k in keep]
    if args.corners:
        corner_bias(spec, corners, args.frames, right)
        return
    cam = camera(args.camera)
    size = (
        None
        if args.size == "first"
        else (float(args.size.split(",")[0]), float(args.size.split(",")[1]))
    )
    flat = json.loads(args.baseline.read_text()) if args.baseline else None
    groups: dict[str, list[Box]] = {}
    for name, t in spec["tracks"].items():
        if args.only and name not in args.only:
            continue
        mask_of = masks(args.cache / f"{name}.npz") if args.cache else {}
        placed, got = follow(
            t, corners, center, cam, args.frames, right, mask_of, size, not args.mono
        )
        print(f"{name}: sheet {100 * got[0]:.1f} x {100 * got[1]:.1f} cm")
        w, h = t["size"]
        fast = turns(t["gyro"], args.turn, args.pad)
        for idx, posed in t["keypoints"].items():
            i = int(idx)
            if i == t["frames"][0]:
                continue
            b = flat[name].get(idx) if flat else None
            box = Box(
                name,
                i,
                i in fast,
                unit(posed, w, h, keep),
                [inside(q, w, h) for q in placed[i]],
                None if flat is None else (unit(b, w, h, keep) if b else [None] * len(keep)),
            )
            for g in ("all", "turns" if box.turn else "elsewhere", name):
                groups.setdefault(g, []).append(box)
            if args.overlays:
                args.overlays.mkdir(parents=True, exist_ok=True)
                draw(args.overlays / f"{name}-{i}.jpg", args.frames, t["video"], i, box, names)
    for g in ("all", "turns", "elsewhere", *spec["tracks"]):
        if g in groups:
            for line in report(g, groups[g], names):
                print(line)


if __name__ == "__main__":
    main()
