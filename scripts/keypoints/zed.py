"""Score keypoint tracking on the ZED tracks in zed.json, as the admin
Keypoints page's tracking check does, in one process.

Each track is followed from its first posed box through its last, with the
first box's keypoints to start from and none of the later ones, and the
keypoints tracking places are compared with the posed ones on every later
box. The numbers are the check's:

    kept      boxes tracking placed keypoints on, of the posed boxes after
              each track's first
    median    of each box's farthest keypoint from the posed one, in video
    p90       pixels, over boxes with a keypoint placed by both
    missed    keypoints posed that tracking left unlabeled (centers aside)
    extra     keypoints tracking placed that weren't posed (centers aside)
    worst     the boxes farthest off, with how many frames they were tracked

They're printed over all tracks, for boxes inside and outside the camera's
turns, and for each track. A turn is a run of frames the camera turned at
--turn degrees a second or more (gyro in zed.json: from the clip's first
frame, each frame's mean rate since the one before, from the recording's
IMU), merged across gaps of up to --pad frames and widened by --pad on each
side.

SAM's masks on the GPU depend on what else the process ran before them, and
small differences in them move tracked corners a lot, so masks are kept in
--cache the first time a track is followed and taken from there after. The
cache is keyed by what SAM is asked, so a new first box or model asks again;
--fresh asks again regardless.

--depth holds each mask against the frame's depth as the worker trims it
(depth.trim): boxes are also scored on frames where the trim takes at least
--leak of the mask ("leaks") and the rest ("no leak"), and --trim tracks on
the trimmed masks instead of SAM's.

--gyro gives tracking how the camera turned between frames, as the API does
in track tasks for videos with a gyro: integrated from the IMU samples
zed.json keeps for each video between the frames' capture times, and turned
into the corrected left camera. Each track's gyro also has every clip frame's
capture time (frame_ns), and videos holds each video's corrected left camera
and its IMU samples over the tracks' clips. --step tracks every n-th frame only, as a
track of a video imported at a lower frame rate would run, on the masks SAM
found on every frame, and scores the boxes posed on those frames.

--labels takes zed.sql's output, the tracks' boxes as they are in the
database now, in place of the ones in zed.json, and --write saves the result
as a new zed.json.

--stereo also tracks each track in the right eye, as track tasks do for
videos with depth, and prints each posed box's error beside how the eyes
compared on it: the IoU of their masks and how far apart they put keypoints.
It then prints the share of boxes --large px or more off, and of the rest,
that each threshold on either would flag. It needs the right eye's frames and
the depth in --frames as the bucket has them (right/, depth/, depth-mask/ and
depth.json), and keeps the right eye's masks in --cache beside the left's.

Run through zed.sh, which starts the worker image.
"""

import argparse
import bisect
import hashlib
import itertools
import json
import math
from collections.abc import Callable, Iterable, Iterator
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import numpy as np
import numpy.typing as npt
from krill.v1 import worker_pb2

from krill_worker import depth, right_eye
from krill_worker import keypoints as kp
from krill_worker.frames import decode_frame
from krill_worker.prelabelers import Frame
from krill_worker.track import BoxPrompt, CutOff, Mask, Prompt, mask_box

WORST = 10
# The API's longest gap between gyro samples to integrate a turn across.
GYRO_MAX_GAP_NS = 50_000_000


class Frames:
    """JPEG frames in a directory laid out as the bucket is."""

    def __init__(self, root: Path) -> None:
        self.root = root

    def get(self, video: int, idx: int) -> bytes:
        return (self.root / f"videos/{video}/frames/{idx:06d}.jpg").read_bytes()

    def geometry(self, video: int) -> right_eye.Stereo:
        info = json.loads((self.root / f"videos/{video}/depth.json").read_text())
        return right_eye.Stereo(info["focal_length"] / info["frame_width"], info["baseline_m"])

    def view(self, video: int, idx: int) -> right_eye.View:
        """The right eye's frame and the depth, as run_track loads them."""
        v = self.root / f"videos/{video}"
        right = decode_frame((v / f"right/{idx:06d}.jpg").read_bytes())
        mm, flags = depth.decode(
            (v / f"depth/{idx:06d}.png").read_bytes(),
            (v / f"depth-mask/{idx:06d}.png").read_bytes(),
        )
        return right_eye.View(right, mm, flags)


class Depth:
    """Depth PNGs in a directory laid out as the bucket is."""

    def __init__(self, root: Path) -> None:
        self.root = root

    def get(self, video: int, idx: int) -> tuple[depth.DepthMm, depth.Flags] | None:
        d = self.root / f"videos/{video}/depth/{idx:06d}.png"
        m = self.root / f"videos/{video}/depth-mask/{idx:06d}.png"
        if not (d.exists() and m.exists()):
            return None
        return depth.decode(d.read_bytes(), m.read_bytes())


@dataclass
class Trims:
    """How a track's masks fared against depth: the share of each frame's
    mask trim takes off, and the masks it leaves."""

    cut: dict[int, float] = field(default_factory=dict)
    masks: dict[int, Mask | None] = field(default_factory=dict)


def trims(spec: dict[str, Any], masks: dict[str, Mask | None], d: Depth, far: float) -> Trims:
    out = Trims()
    first, last = spec["frames"]
    for i in range(first, last + 1):
        m = masks[str(i)]
        out.masks[i] = m
        found = None if m is None or not m.any() else d.get(spec["video"], i)
        if m is None or found is None:
            continue
        trimmed = depth.trim(m, *found, far=far)
        out.cut[i] = 1 - np.count_nonzero(trimmed) / np.count_nonzero(m)
        out.masks[i] = trimmed
    return out


class Sam:
    """SAM, loaded the first time a mask isn't in the cache."""

    def __init__(self, model: str) -> None:
        self.model = model
        self.sam: Any = None

    def get(self) -> Any:
        if self.sam is None:
            from krill_worker.sam import SamTracker

            self.sam = SamTracker(self.model)
        return self.sam


class Masks:
    """A track's SAM masks, kept on disk by what SAM was asked."""

    def __init__(self, path: Path, key: str) -> None:
        self.path = path
        self.key = key
        self.masks: dict[str, Mask | None] = {}
        self.changed = False
        if path.exists():
            with np.load(path) as data:
                if str(data["key"]) == key:
                    shape = tuple(data["shape"])
                    for name in data.files:
                        if name.startswith("m:"):
                            bits = np.unpackbits(data[name])[: shape[0] * shape[1]]
                            self.masks[name[2:]] = bits.reshape(shape).astype(bool)
                        elif name.startswith("none:"):
                            self.masks[name[5:]] = None

    def save(self, shape: tuple[int, int]) -> None:
        if not self.changed:
            return
        out: dict[str, Any] = {"key": np.array(self.key), "shape": np.array(shape)}
        for name, m in self.masks.items():
            if m is None:
                out[f"none:{name}"] = np.zeros(0)
            else:
                out[f"m:{name}"] = np.packbits(m.ravel())
        self.path.parent.mkdir(parents=True, exist_ok=True)
        np.savez_compressed(self.path, **out)


class RightMasks:
    """SAM's tracking of a track in the right eye, kept on disk like Masks.

    Tracking starts on whichever frame the right eye can, so the frame being
    stepped is set in at before each step.
    """

    def __init__(self, sam: Sam, path: Path, video: int, idxs: list[int]) -> None:
        self.sam = sam
        self.path = path
        self.video = video
        self.idxs = idxs
        self.at = idxs[0]
        self.masks: Masks | None = None

    def track(self, frames: Iterable[tuple[Frame, Any]], prompt: Prompt) -> Iterator[Mask | None]:
        assert isinstance(prompt, BoxPrompt)
        idxs = [i for i in self.idxs if i >= self.at]
        box = [round(v, 6) for v in prompt.box]
        asked = json.dumps([self.sam.model, self.video, idxs, box, "right"])
        masks = Masks(self.path, hashlib.sha256(asked.encode()).hexdigest())
        self.masks = masks
        if all(str(i) in masks.masks for i in idxs):
            for i, _ in zip(idxs, frames, strict=False):
                yield masks.masks[str(i)]
            return
        masks.masks = {}
        masks.changed = True
        for i, m in zip(idxs, self.sam.get().track(frames, prompt), strict=False):
            masks.masks[str(i)] = m
            yield m


@dataclass(eq=False)
class Posed:
    track: str
    idx: int
    tracked: int
    hand: kp.Keypoints
    placed: kp.Keypoints | None
    turn: bool
    w: float
    h: float
    eyes: right_eye.Check | None = None

    def error(self) -> float | None:
        """The farthest keypoint from the posed one, in video pixels."""
        if self.placed is None:
            return None
        both = labeled(self.hand) & labeled(self.placed)
        if not both.any():
            return None
        d = (self.hand[both, :2] - self.placed[both, :2]) * (self.w, self.h)
        return float(np.hypot(d[:, 0], d[:, 1]).max())


@dataclass
class Result:
    boxes: list[Posed] = field(default_factory=list)

    def lines(self, names: list[str], centers: set[int]) -> list[str]:
        found = [b for b in self.boxes if b.placed is not None and labeled(b.placed).any()]
        missed = extra = 0
        per: list[list[float]] = [[] for _ in names]
        worst: list[tuple[float, Posed]] = []
        for b in found:
            assert b.placed is not None
            hand, placed = labeled(b.hand), labeled(b.placed)
            for i in range(len(names)):
                if i in centers:
                    continue
                missed += bool(hand[i] and not placed[i])
                extra += bool(placed[i] and not hand[i])
            errs = [
                math.hypot(
                    (b.hand[i, 0] - b.placed[i, 0]) * b.w,
                    (b.hand[i, 1] - b.placed[i, 1]) * b.h,
                )
                for i in range(len(names))
                if hand[i] and placed[i]
            ]
            for i, e in zip(np.flatnonzero(hand & placed), errs, strict=True):
                per[i].append(e)
            if errs:
                worst.append((max(errs), b))
        n = len(self.boxes)
        kept = f"{len(found)}/{n} ({100 * len(found) / n:.0f}%)" if n else "0/0"
        med, p90 = median_p90([e for e, _ in worst])
        out = [
            f"kept {kept}  compared {len(worst)}  median {med:.1f} px  p90 {p90:.1f} px  "
            f"missed {missed}  extra {extra}"
        ]
        for name, errs in zip(names, per, strict=True):
            if errs:
                m, p = median_p90(errs)
                out.append(f"    {name:14} {len(errs):3d}  median {m:6.1f}  p90 {p:6.1f}")
        worst.sort(key=lambda w: -w[0])
        for e, b in worst[:WORST]:
            out.append(f"    worst {b.track} frame {b.idx} ({b.tracked} tracked): {e:.1f} px")
        lost = [b for b in self.boxes if b not in found]
        if lost:
            out.append("    lost " + ", ".join(f"{b.track} frame {b.idx}" for b in lost))
        return out


def labeled(points: kp.Keypoints) -> npt.NDArray[np.bool_]:
    return np.asarray(points[:, 2] > kp.UNLABELED)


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


def normalized(points: list[Any], count: int) -> kp.Keypoints:
    out = np.zeros((count, 3))
    for i, p in enumerate(points[:count]):
        if p is not None:
            out[i] = (p[0], p[1], kp.VISIBLE)
    return out


def qmul(a: npt.NDArray[np.float64], b: npt.NDArray[np.float64]) -> npt.NDArray[np.float64]:
    return np.array(
        [
            a[0] * b[0] - a[1] * b[1] - a[2] * b[2] - a[3] * b[3],
            a[0] * b[1] + a[1] * b[0] + a[2] * b[3] - a[3] * b[2],
            a[0] * b[2] - a[1] * b[3] + a[2] * b[0] + a[3] * b[1],
            a[0] * b[3] + a[1] * b[2] - a[2] * b[1] + a[3] * b[0],
        ]
    )


def conj(q: npt.NDArray[np.float64]) -> npt.NDArray[np.float64]:
    return np.array([q[0], -q[1], -q[2], -q[3]])


def rotation_quat(m: list[float]) -> npt.NDArray[np.float64]:
    """As the API's rotationQuat, for the small turns rectification makes."""
    tr = m[0] + m[4] + m[8]
    if tr <= 0:
        raise ValueError("rectification turns the camera more than a quarter")
    s = 2 * math.sqrt(1 + tr)
    q = np.array([s / 4, (m[7] - m[5]) / s, (m[2] - m[6]) / s, (m[3] - m[1]) / s])
    return np.asarray(q / np.linalg.norm(q), np.float64)


class Gyro:
    """How a video's corrected camera turned between frames, from its gyro,
    as the API's gyroTurns works it out for track tasks."""

    def __init__(self, video: dict[str, Any]) -> None:
        cam, imu = video["camera"], video["imu"]
        self.ts: list[int] = imu["timestamp_ns"]
        self.rates = np.radians(np.array(imu["gyro_deg_s"], np.float64))
        self.rect = rotation_quat(cam["rotation"])
        w, h = cam["width"], cam["height"]
        self.k = (cam["fx"] / w, cam["fy"] / h, cam["cx"] / w, cam["cy"] / h)

    def between(self, t0: int, t1: int) -> worker_pb2.CameraTurn | None:
        ts = self.ts
        if t1 <= t0:
            return None
        i = bisect.bisect_right(ts, t0) - 1
        if i < 0 or i + 1 >= len(ts) or ts[-1] < t1:
            return None
        body = np.array([1.0, 0, 0, 0])
        t = t0
        while t < t1:
            if ts[i + 1] - ts[i] > GYRO_MAX_GAP_NS:
                return None
            end = min(ts[i + 1], t1)
            v = self.rates[i] * ((end - t) / 1e9)
            angle = float(np.linalg.norm(v))
            if angle > 0:
                half = math.sin(angle / 2) / angle
                body = qmul(body, np.array([math.cos(angle / 2), *(v * half)]))
            t = end
            i += 1
        q = qmul(qmul(self.rect, conj(body)), conj(self.rect))
        q = q / np.linalg.norm(q)
        if q[0] < 0:
            q = -q
        fx, fy, cx, cy = self.k
        return worker_pb2.CameraTurn(w=q[0], x=q[1], y=q[2], z=q[3], fx=fx, fy=fy, cx=cx, cy=cy)


def frame_turns(
    spec: dict[str, Any], gyro: Gyro, idxs: list[int]
) -> list[worker_pb2.CameraTurn | None]:
    """The turn a track task gives each of the frames, none on the first."""
    g = spec["gyro"]
    at = [g["frame_ns"][i - g["from"]] for i in idxs]
    turns: list[worker_pb2.CameraTurn | None] = [None]
    return turns + [gyro.between(a, b) for a, b in itertools.pairwise(at)]


def follow(
    name: str,
    spec: dict[str, Any],
    schema: kp.Schema,
    frames: Frames,
    sam: Sam,
    cache: Path,
    against: tuple[Depth, float, bool] | None = None,
    gyro: Gyro | None = None,
    step: int = 1,
    eyes: dict[int, right_eye.Check] | None = None,
) -> tuple[dict[int, kp.Keypoints | None], Trims | None]:
    """Keypoints tracking places on every step-th frame, normalized, as
    run_track reports them for a tracking check, or None where it drops the
    box.

    against is the depth to hold SAM's masks against, the far cut, and
    whether to track on the trimmed masks. With eyes, the right eye is
    tracked too, as run_track does for videos with depth, and how it compares
    with the left is put there for each frame."""
    first, last = spec["frames"]
    idxs = list(range(first, last + 1))
    images = [decode_frame(frames.get(spec["video"], i)) for i in idxs]
    h, w = images[0].shape[:2]
    box = tuple(spec["boxes"][str(first)])
    asked = json.dumps([sam.model, spec["video"], idxs, box, [w, h]])
    masks = Masks(cache / f"{name}.npz", hashlib.sha256(asked.encode()).hexdigest())
    if not all(str(i) in masks.masks for i in idxs):
        masks.masks = {}
        tracked = sam.get().track(((im, None) for im in images), BoxPrompt(box))
        for i, m in zip(idxs, tracked, strict=True):
            masks.masks[str(i)] = m
        masks.changed = True

    def segment_on(i: int, image: Frame, kept: Masks = masks) -> kp.Segment:
        def segment(b: tuple[float, float, float, float]) -> Mask | None:
            key = f"{i}:" + ",".join(f"{v:.4f}" for v in b)
            if key not in kept.masks:
                kept.masks[key] = sam.get().segment(image, [BoxPrompt(b)])[0]
                kept.changed = True
            return kept.masks[key]

        return segment

    start = normalized(spec["keypoints"][str(first)], schema.count)
    start[:, 0] *= w
    start[:, 1] *= h
    tracker = kp.KeypointTracker(schema, None, start)
    right = RightMasks(sam, cache / f"{name}-right.npz", spec["video"], idxs)
    segments = Masks(cache / f"{name}-right-segments.npz", "segments")
    eye = None
    if eyes is not None:
        eye = right_eye.RightEye(right, frames.geometry(spec["video"]), schema)
    cut_off = CutOff()
    out: dict[int, kp.Keypoints | None] = {}
    trimmed = None if against is None else trims(spec, masks.masks, against[0], against[1])
    idxs, images = idxs[::step], images[::step]
    turns = frame_turns(spec, gyro, idxs) if gyro is not None else [None] * len(idxs)
    for i, image, turn in zip(idxs, images, turns, strict=True):
        mask = masks.masks[str(i)]
        if trimmed is not None and against is not None and against[2]:
            mask = trimmed.masks[i]
        moved = None if turn is None else kp.turn_of(turn, image.shape)
        points = tracker.step(image, mask, segment_on(i, image), moved)
        if eye is not None and eyes is not None:
            right.at = i
            view = frames.view(spec["video"], i)
            eyes[i] = eye.step(mask, points, view, segment_on(i, view.right, segments))
        b = None if mask is None else mask_box(mask)
        if b is None or cut_off(b):
            out[i] = None
            continue
        placed = points.copy()
        placed[:, 0] /= w
        placed[:, 1] /= h
        out[i] = placed
    masks.save((h, w))
    if right.masks is not None:
        right.masks.save((h, w))
    segments.save((h, w))
    return out, trimmed


def relabel(spec: dict[str, Any], posed: dict[str, list[dict[str, Any]]]) -> None:
    """Replace each track's boxes with the ones posed in the database."""
    for name, t in spec["tracks"].items():
        boxes = posed.get(str(t["track_id"]))
        if not boxes:
            raise SystemExit(f"--labels has no boxes posed on {name}'s track {t['track_id']}")
        t["frames"] = [boxes[0]["idx"], boxes[-1]["idx"]]
        t["boxes"] = {str(b["idx"]): [round(v, 5) for v in b["box"]] for b in boxes}
        t["keypoints"] = {
            str(b["idx"]): [
                [round(k[i], 5), round(k[i + 1], 5)] if k[i + 2] > kp.UNLABELED else None
                for i in range(0, len(k), 3)
            ]
            for b in boxes
            for k in [b["keypoints"]]
        }
        gyro = t["gyro"]
        end = gyro["from"] + len(gyro["deg_s"])
        if not gyro["from"] <= t["frames"][0] <= t["frames"][1] < end:
            raise SystemExit(f"{name}'s boxes run past the clip zed.json has the gyro for")


def formatted(v: Any, depth: int = 0) -> str:
    """JSON with a line for each frame."""
    nested = isinstance(v, dict) and any(isinstance(x, dict | list) for x in v.values())
    if not nested or depth >= 4 or set(v) <= {"from", "deg_s", "frame_ns"}:
        return json.dumps(v, separators=(", ", ": "))
    pad = "  " * (depth + 1)
    items = [f"{pad}{json.dumps(k)}: {formatted(x, depth + 1)}" for k, x in v.items()]
    return "{\n" + ",\n".join(items) + "\n" + "  " * depth + "}"


def scored(
    name: str,
    spec: dict[str, Any],
    placed: dict[int, kp.Keypoints | None],
    turn: set[int],
    count: int,
) -> Iterator[Posed]:
    first = spec["frames"][0]
    w, h = spec["size"]
    for idx, points in spec["keypoints"].items():
        i = int(idx)
        if i == first or i not in placed:
            continue
        yield Posed(name, i, i - first, normalized(points, count), placed[i], i in turn, w, h)


def rounded(v: float | None) -> float | None:
    return None if v is None else round(v, 5)


def flags(boxes: list[Posed], large: float, width: float) -> list[str]:
    """Each box's error beside how the eyes compared on it, and the share of
    drifted and good boxes each threshold flags."""
    rows = [
        (b, e, b.eyes or right_eye.Check()) for b in boxes for e in [b.error()] if e is not None
    ]
    out = ["eyes", "    box                     error  masks  keypoints apart"]
    for b, e, c in sorted(rows, key=lambda r: -r[1]):
        m = "-" if c.masks is None else f"{c.masks:.3f}"
        k = "-" if c.keypoints is None else f"{c.keypoints * width:.1f} px"
        out.append(f"    {b.track:12} {b.idx:6d} {e:9.1f}  {m:5}  {k}")
    drifted = [c for _, e, c in rows if e >= large]
    good = [c for _, e, c in rows if e < large]
    out.append(f"    {len(drifted)} boxes {large:g} px or more off, {len(good)} closer")

    def share(checks: list[right_eye.Check], flagged: Callable[[right_eye.Check], bool]) -> str:
        n = sum(flagged(c) for c in checks)
        return f"{n:3d}/{len(checks)} ({100 * n / max(len(checks), 1):3.0f}%)"

    out.append("    masks below   drifted flagged   good flagged")
    for t in np.arange(0.70, 1.0001, 0.025):
        below = lambda c, t=t: c.masks is not None and c.masks < t  # noqa: E731
        out.append(f"    {t:5.3f}         {share(drifted, below)}    {share(good, below)}")
    out.append("    keypoints over   drifted flagged   good flagged")
    for px in range(10, 101, 5):
        over = lambda c, px=px: c.keypoints is not None and c.keypoints * width > px  # noqa: E731
        out.append(f"    {px:3d} px          {share(drifted, over)}    {share(good, over)}")
    return out


def main() -> None:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--tracks", type=Path, required=True, help="zed.json")
    p.add_argument("--frames", type=Path, required=True, help="frames laid out as the bucket")
    p.add_argument("--cache", type=Path, required=True, help="where SAM's masks are kept")
    p.add_argument("--fresh", action="store_true", help="ask SAM again instead of the cache")
    p.add_argument("--model", default="facebook/sam2.1-hiera-small")
    p.add_argument("--turn", type=float, default=30.0, help="degrees a second (default 30)")
    p.add_argument("--pad", type=int, default=2, help="frames (default 2)")
    p.add_argument("--only", action="append", help="just this track; repeatable")
    p.add_argument("--gyro", action="store_true", help="start flow from the camera's turns")
    p.add_argument(
        "--step",
        type=int,
        default=1,
        help="track every n-th frame, as in a video imported at 1/n the frame rate, "
        "with the masks of every frame, and score the boxes posed on them (default 1)",
    )
    p.add_argument("--labels", type=Path, help="zed.sql's output, in place of zed.json's boxes")
    p.add_argument("--write", type=Path, help="save zed.json with --labels' boxes here")
    p.add_argument("--json", type=Path, help="also write each box's keypoints here")
    p.add_argument(
        "--stereo",
        action="store_true",
        help="track the right eye too, and score how often its disagreement flags drift",
    )
    p.add_argument(
        "--large",
        type=float,
        default=30.0,
        help="px of error that is drift (default 30)",
    )
    p.add_argument("--depth", type=Path, help="depth laid out as the bucket, to hold masks against")
    p.add_argument("--trim", action="store_true", help="track on the masks --depth trims")
    p.add_argument("--far", type=float, default=depth.FAR, help=f"default {depth.FAR}")
    p.add_argument("--leak", type=float, default=0.02, help="share of a mask (default 0.02)")
    args = p.parse_args()
    if args.trim and not args.depth:
        raise SystemExit("--trim needs --depth")

    spec = json.loads(args.tracks.read_text())
    if args.labels:
        relabel(spec, json.loads(args.labels.read_text()))
    if args.write:
        args.write.write_text(formatted(spec) + "\n")
    layouts = {json.dumps(lt, sort_keys=True) for lt in spec["label_types"].values()}
    if len(layouts) != 1:
        raise SystemExit(
            "the label types in zed.json need the same keypoints to be scored together"
        )
    lt = next(iter(spec["label_types"].values()))
    quads = tuple(
        kp.Quad((c[0], c[1], c[2], c[3]), False, q.get("center"))
        for q in lt["quads"]
        for c in [q["corners"]]
    )
    schema = kp.Schema(len(lt["keypoints"]), quads)
    centers = {q.center for q in quads if q.center is not None}
    frames = Frames(args.frames)
    sam = Sam(args.model)
    if args.fresh:
        for f in args.cache.glob("*.npz"):
            f.unlink()
    results: dict[str, Result] = {}
    dump: dict[str, Any] = {}
    for name, t in spec["tracks"].items():
        if args.only and name not in args.only:
            continue
        against = None if args.depth is None else (Depth(args.depth), args.far, args.trim)
        gyro = Gyro(spec["videos"][str(t["video"])]) if args.gyro else None
        eyes: dict[int, right_eye.Check] | None = {} if args.stereo else None
        placed, trimmed = follow(
            name, t, schema, frames, sam, args.cache, against, gyro, args.step, eyes
        )
        turn = turns(t["gyro"], args.turn, args.pad)
        leaks = set()
        if trimmed is not None:
            leaks = {i for i, c in trimmed.cut.items() if c >= args.leak}
            cut = list(trimmed.cut.values())
            print(
                f"{name}: depth on {len(cut)} of {len(trimmed.masks)} frames, "
                f"cut on {sum(c > 0 for c in cut)}, at least {args.leak:.0%} on {len(leaks)}, "
                f"mean cut {100 * float(np.mean(cut)) if cut else 0:.2f}%"
            )
        for b in scored(name, t, placed, turn, schema.count):
            if eyes is not None:
                b.eyes = eyes[b.idx]
            keys = ["all", "turns" if b.turn else "elsewhere", name]
            if trimmed is not None:
                keys.append("leaks" if b.idx in leaks else "no leak")
            for key in keys:
                results.setdefault(key, Result()).boxes.append(b)
        dump[name] = {str(i): None if v is None else v.round(5).tolist() for i, v in placed.items()}
        if eyes is not None:
            dump[f"{name}:eyes"] = {
                str(i): [rounded(c.masks), rounded(c.keypoints)] for i, c in eyes.items()
            }
    for key in ("all", "turns", "elsewhere", "leaks", "no leak", *spec["tracks"]):
        if key not in results:
            continue
        lines = results[key].lines(lt["keypoints"], centers)
        print(f"{key:12} {lines[0]}")
        for line in lines[1:]:
            print(line)
    if args.stereo and "all" in results:
        width = next(iter(spec["tracks"].values()))["size"][0]
        for line in flags(results["all"].boxes, args.large, width):
            print(line)
    if args.json:
        args.json.write_text(json.dumps(dump) + "\n")


if __name__ == "__main__":
    main()
