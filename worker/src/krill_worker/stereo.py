"""Finding a box of a stereo frame's left eye in its right eye.

The eyes are rectified, so a point on a row of the left eye lies on the same
row of the right one, shifted left by its disparity. The box is found by
matching its pixels along those rows, then SAM segments the object in both
eyes. The masks of one object differ only by that shift, so a pair that
doesn't line up up to a shift means SAM found something else in one eye, and
the box is dropped rather than guessed.
"""

from collections.abc import Callable, Sequence
from dataclasses import dataclass, replace
from typing import Any

import cv2
import numpy as np
import numpy.typing as npt

from krill_worker.prelabelers import Frame
from krill_worker.track import Mask

Gray = npt.NDArray[np.uint8]
# Pixel x0, y0, x1, y1, ends exclusive.
Rect = tuple[int, int, int, int]
# x, y, visibility per keypoint, in pixels.
Points = npt.NDArray[np.float64]

# The largest disparity looked for, as a share of the frame's width. The ZED
# X Mini (focal length about 1330 px at 1920 wide, baseline 5 cm) gets there
# at about 15 cm, closer than anything it can focus on.
MAX_DISPARITY = 0.25
# A box's long side while searching all disparities. The match is refined at
# full size afterwards.
SEARCH_SIDE = 96
# Correlation below this matched different pixels. It only places SAM's
# prompt, which the masks then check, so dark objects behind bubbles still
# get a chance.
MIN_MATCH = 0.35
# A left mask overlapping its box less than this isn't of the labeled object,
# so it can't tell where that object went.
MIN_BOX_IOU = 0.5
# Mask rows may differ by this share of the object's height, at least
# ROW_SLACK pixels, from SAM's edges and the rectification's ~1 px error.
ROW_TOLERANCE = 0.1
ROW_SLACK = 3
# One object's two masks are the same size up to its turn between eyes 5 cm
# apart, a few percent at the distances it's labeled at.
MIN_SIZE_RATIO = 0.85
# Shifted, the left mask must overlap the right one this much. SAM's masks of
# one object in the two eyes overlap 0.9 or more, and of neighbours far less.
MIN_MASK_IOU = 0.75
# The masks' shift may differ from the matched pixels' by this share of the
# box's width, at least SHIFT_SLACK pixels, since the box also holds
# background at other depths.
SHIFT_TOLERANCE = 0.15
SHIFT_SLACK = 6
# A keypoint's patch is this many pixels each way, and it moves along its row
# at most this share of the object's disparity, at least KEYPOINT_SLACK, from
# where the object's shift puts it. Corners of a crate's floor and rim lie at
# different depths.
KEYPOINT_PATCH = 12
KEYPOINT_REACH = 0.25
KEYPOINT_SLACK = 6
MIN_KEYPOINT_MATCH = 0.6


@dataclass(frozen=True)
class Found:
    """A box carried to the right eye.

    Points move left by shift at the left eye's column origin, changing by
    skew per column, since an object turned away from the eyes is nearer on
    one side. Keypoints are moved each by its own match. An object cut by the
    left eye's right edge shows more of itself in the right eye, which ends
    at right_edge.
    """

    shift: float
    skew: float = 0.0
    origin: float = 0.0
    keypoints: Points | None = None
    right_edge: int | None = None

    def shift_at(self, x: float) -> float:
        return self.shift + self.skew * (x - self.origin)


@dataclass(frozen=True)
class Dropped:
    reason: str


Result = Found | Dropped


def to_gray(frame: Frame) -> Gray:
    return np.asarray(cv2.cvtColor(frame, cv2.COLOR_RGB2GRAY), dtype=np.uint8)


def pixel_rect(box: tuple[float, float, float, float], shape: tuple[int, ...]) -> Rect:
    h, w = shape[:2]
    x, y, bw, bh = box
    x0, y0 = max(0, round(x * w)), max(0, round(y * h))
    x1, y1 = min(w, round((x + bw) * w)), min(h, round((y + bh) * h))
    return x0, y0, max(x1, x0 + 1), max(y1, y0 + 1)


def _peak(scores: npt.NDArray[np.float32]) -> tuple[float, float]:
    """The best score's index, to a fraction by a parabola through its
    neighbours, and the score."""
    i = int(np.argmax(scores))
    best = float(scores[i])
    if 0 < i < len(scores) - 1:
        a, b, c = (float(v) for v in scores[i - 1 : i + 2])
        denom = a - 2 * b + c
        if denom < 0:
            return i + 0.5 * (a - c) / denom, best
    return float(i), best


def _match_row(
    template: npt.NDArray[np.integer[Any] | np.floating[Any]],
    strip: npt.NDArray[np.integer[Any] | np.floating[Any]],
    offsets: npt.NDArray[np.int64],
) -> npt.NDArray[np.float32]:
    """Correlation of template with strip at each column offset, -1 where it
    doesn't fit."""
    scores = np.full(len(offsets), -1.0, np.float32)
    if template.std() < 1:
        return scores
    res = cv2.matchTemplate(strip, template, cv2.TM_CCOEFF_NORMED)[0]
    ok = (offsets >= 0) & (offsets < len(res))
    scores[ok] = res[offsets[ok]]
    return np.nan_to_num(scores, nan=-1.0)


def disparity(left: Gray, right: Gray, rect: Rect) -> tuple[float, float]:
    """How far left the box's pixels sit in the right eye, and how well they
    match there.

    The right eye is padded on the left, so an object partly past its edge
    still matches by the part that isn't.
    """
    w = left.shape[1]
    x0, y0, x1, y1 = rect
    reach = int(MAX_DISPARITY * w)
    template = left[y0:y1, x0:x1]
    strip = cv2.copyMakeBorder(right[y0:y1], 0, 0, reach, 0, cv2.BORDER_REPLICATE)
    # Column x of the right eye is column x + reach of strip, so the box at
    # disparity d starts at x0 - d + reach.
    scale = min(1.0, SEARCH_SIDE / max(x1 - x0, y1 - y0))
    small_t = cv2.resize(template, None, fx=scale, fy=scale, interpolation=cv2.INTER_AREA)
    small_s = cv2.resize(strip, None, fx=scale, fy=scale, interpolation=cv2.INTER_AREA)
    ds = np.arange(0, reach + 1, max(1, round(1 / scale)))
    coarse = _match_row(small_t, small_s, np.round((x0 - ds + reach) * scale).astype(np.int64))
    d0 = int(ds[int(np.argmax(coarse))])
    step = max(2, round(2 / scale))
    fine_ds = np.arange(max(0, d0 - step), min(reach, d0 + step) + 1)
    c0 = x0 - int(fine_ds[-1]) + reach
    sub = strip[:, c0 : x1 - int(fine_ds[0]) + reach]
    fine = _match_row(template, sub, (x0 - fine_ds + reach - c0).astype(np.int64))
    i, score = _peak(fine)
    return float(fine_ds[0] + i), score


def bounds(mask: Mask) -> Rect | None:
    rows = np.flatnonzero(mask.any(axis=1))
    cols = np.flatnonzero(mask.any(axis=0))
    if len(rows) == 0:
        return None
    return int(cols[0]), int(rows[0]), int(cols[-1]) + 1, int(rows[-1]) + 1


def rect_iou(a: Rect, b: Rect) -> float:
    iw = min(a[2], b[2]) - max(a[0], b[0])
    ih = min(a[3], b[3]) - max(a[1], b[1])
    if iw <= 0 or ih <= 0:
        return 0.0
    inter = iw * ih
    area = (a[2] - a[0]) * (a[3] - a[1]) + (b[2] - b[0]) * (b[3] - b[1])
    return inter / (area - inter)


def shifted_iou(left: Mask, right: Mask, rows: slice, shift: int) -> float:
    """IoU of the right mask with the left one moved shift pixels left, in
    the right eye's frame, over the columns both eyes see."""
    lm, rm = left[rows], right[rows]
    w = lm.shape[1]
    moved = np.zeros_like(lm)
    if shift >= 0:
        moved[:, : w - shift] = lm[:, shift:]
        rm = rm[:, : w - shift]
        moved = moved[:, : w - shift]
    else:
        moved[:, -shift:] = lm[:, :shift]
    union = int(np.count_nonzero(moved | rm))
    return int(np.count_nonzero(moved & rm)) / union if union else 0.0


def compare(left: Mask | None, right: Mask | None, box: Rect, guess: float) -> Result:
    """Whether the masks are one object seen from the two eyes, and if so how
    far it moved.

    box is the labeled box in the left eye, and guess the disparity its
    pixels matched at.
    """
    if left is None or right is None:
        return Dropped("SAM found no object")
    lb, rb = bounds(left), bounds(right)
    if lb is None or rb is None:
        return Dropped("SAM found no object")
    if rect_iou(lb, box) < MIN_BOX_IOU:
        return Dropped("SAM's left mask doesn't fill the box")
    w = left.shape[1]
    lw, lh = lb[2] - lb[0], lb[3] - lb[1]
    rw = rb[2] - rb[0]
    tol = max(ROW_SLACK, ROW_TOLERANCE * lh)
    if abs(rb[1] - lb[1]) > tol or abs(rb[3] - lb[3]) > tol:
        return Dropped("the masks cover different rows")
    # An object past the right eye's left edge is cut there, so its width
    # and left edge say nothing. One past the left eye's right edge shows
    # more of itself in the right eye, so its right edge says nothing.
    cut = rb[0] == 0
    widens = lb[2] == w or box[2] == w
    if not (cut or widens) and not MIN_SIZE_RATIO <= rw / lw <= 1 / MIN_SIZE_RATIO:
        return Dropped("the masks differ in width")
    if cut:
        first: float = lb[2] - rb[2]
    elif widens:
        first = lb[0] - rb[0]
    else:
        first = (lb[0] + lb[2] - rb[0] - rb[2]) / 2
    if abs(first - guess) > max(SHIFT_SLACK, SHIFT_TOLERANCE * (box[2] - box[0])):
        return Dropped("SAM's right mask is off where the pixels match")
    rows = slice(min(lb[1], rb[1]), max(lb[3], rb[3]))
    best, shift = max(
        (shifted_iou(left, right, rows, s), s) for s in range(round(first) - 3, round(first) + 4)
    )
    if best < MIN_MASK_IOU:
        return Dropped("the masks' shapes differ")
    if shift < -ROW_SLACK:
        return Dropped("the object would be behind the camera")
    if cut or widens:
        return Found(float(shift), right_edge=rb[2] if widens else None)
    # The masks' edges tell the shift on each side, which the shapes
    # matching up to a shift keep close to the one found.
    s0, s1 = lb[0] - rb[0], lb[2] - rb[2]
    return Found((s0 + s1) / 2, (s1 - s0) / lw, (lb[0] + lb[2]) / 2)


def carry_keypoints(left: Gray, right: Gray, points: Points, found: Found) -> Points | None:
    """Keypoints moved to the right eye, each along its own row, or None when
    a visible one can't be found there.

    Hidden keypoints have nothing to match, so they move with the object.
    """
    h, w = left.shape
    r = KEYPOINT_PATCH
    out = points.copy()
    for i, (x, y, v) in enumerate(points):
        if v == 0:
            continue
        shift = found.shift_at(x)
        reach = max(KEYPOINT_SLACK, round(KEYPOINT_REACH * abs(shift)))
        out[i, 0] = x - shift
        if v != 2:
            continue
        cx, cy = round(x), round(y)
        if not (r <= cx < w - r and r <= cy < h - r):
            continue
        template = left[cy - r : cy + r + 1, cx - r : cx + r + 1]
        guess = round(cx - shift)
        lo = guess - reach - r
        strip = cv2.copyMakeBorder(
            right[cy - r : cy + r + 1, max(0, lo) : max(0, min(w, guess + reach + r + 1))],
            0,
            0,
            max(0, -lo),
            0,
            cv2.BORDER_REPLICATE,
        )
        if strip.shape[1] < template.shape[1]:
            # The keypoint left the right eye, which shows nothing to match.
            continue
        offsets = np.arange(0, 2 * reach + 1)
        scores = _match_row(template, strip, offsets)
        j, score = _peak(scores)
        if score < MIN_KEYPOINT_MATCH:
            return None
        out[i, 0] = guess - reach + j + (x - cx)
    return out


Segment = Callable[[Frame, Sequence[Rect]], list[Mask | None]]


def find(
    left: Frame,
    right: Frame,
    boxes: Sequence[Rect],
    keypoints: Sequence[Points | None],
    segment: Segment,
) -> list[Result]:
    """Each left-eye box in the right eye.

    segment gives SAM's mask of each box on a frame, encoding the frame once.
    """
    lg, rg = to_gray(left), to_gray(right)
    w = left.shape[1]
    guesses = [disparity(lg, rg, b) for b in boxes]
    prompts = [
        (max(0, round(b[0] - d)), b[1], max(1, min(w, round(b[2] - d))), b[3])
        for b, (d, _) in zip(boxes, guesses, strict=True)
    ]
    left_masks = segment(left, boxes)
    right_masks = segment(right, prompts)
    out: list[Result] = []
    for box, (d, score), lm, rm, pts in zip(
        boxes, guesses, left_masks, right_masks, keypoints, strict=True
    ):
        if score < MIN_MATCH:
            out.append(Dropped("the box's pixels match nowhere along its rows"))
            continue
        res = compare(lm, rm, box, d)
        if isinstance(res, Found) and pts is not None:
            moved = carry_keypoints(lg, rg, pts, res)
            res = (
                Dropped("a keypoint matches nowhere along its row")
                if moved is None
                else replace(res, keypoints=moved)
            )
        out.append(res)
    return out
