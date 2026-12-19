"""Cleans up a learned stereo matcher's disparity.

A learned matcher works at a fraction of its input's size and blends the near
and the far disparity as it upsamples, which leaves a band of depths that are
neither around everything, reads the background beside a near object too far,
and leaves surfaces blotchy. refine() fixes those with a second map of the
scene's relative depth from one image (the guide), which is wrong in scale
but has clean, well-placed edges. The disparities stay the matcher's.

Everything here is at WORK_WIDTH across, with disparity in those pixels: the
radii and sizes below are tuned for it.
"""

from dataclasses import dataclass

import cv2
import numpy as np
import numpy.typing as npt

WORK_WIDTH = 960

Disparity = npt.NDArray[np.float32]
Mask = npt.NDArray[np.bool_]

_K3 = np.ones((3, 3), np.uint8)


@dataclass(frozen=True)
class Refinement:
    # A step is where the disparity within radius pixels spans more than this
    # share of the smallest one there.
    radius: int = 5
    step: float = 0.15
    # The guide has a step where it spans more than this share of its own
    # range (1st to 99th percentile) within radius.
    guide_step: float = 0.08
    # Where the guide shows no step, a blend is only made hard if, twice as
    # far out, it spans less than this many times what it does within radius:
    # flat ground on both sides. A floor seen at a low angle keeps changing.
    grow: float = 1.4
    # The guided smoother's strength, and how close two guide values (of 255,
    # rank-equalised) must be to smooth across them.
    smooth: float = 100.0
    smooth_guide: float = 2.0
    # A strong step: the nearer side has this many times the farther one's
    # disparity, and that many pixels more. Far away a ratio alone is within
    # the matcher's noise.
    strong_ratio: float = 1.3
    strong_px: float = 2.0
    # The far side of a strong step takes the disparity found outside this
    # many pixels from it.
    fill_radius: int = 16
    # Patches of up to this many pixels, off from everything around them by
    # more than this share, take the disparity around them.
    patch_size: int = 150
    patch_diff: float = 0.08
    # Filling and patching run this many times: the first round uncovers what
    # the second cleans.
    rounds: int = 2
    # Whether to mark the far side of each strong step, and the shortest
    # scrap of that outline worth keeping, in pixels.
    outline: bool = True
    outline_length: int = 30


def _box(radius: int) -> npt.NDArray[np.uint8]:
    return np.ones((2 * radius + 1,) * 2, np.uint8)


def _span(d: Disparity, radius: int) -> tuple[Disparity, Disparity]:
    """The smallest and largest matched disparity within radius of each pixel.
    The smallest is inf where nothing is matched."""
    unmatched_high = np.where(d > 0, d, np.float32(np.inf))
    unmatched_low = np.where(d > 0, d, np.float32(0))
    return (
        np.asarray(cv2.erode(unmatched_high, _box(radius)), np.float32),
        np.asarray(cv2.dilate(unmatched_low, _box(radius)), np.float32),
    )


def _strong(
    lo: npt.NDArray[np.float32], hi: npt.NDArray[np.float32], r: Refinement
) -> npt.NDArray[np.bool_]:
    return np.asarray((hi > r.strong_ratio * lo) & (hi - lo > r.strong_px), np.bool_)


def _guide_maps(
    guide: npt.NDArray[np.float32], bins: int = 4096
) -> tuple[npt.NDArray[np.float32], npt.NDArray[np.uint8], float]:
    """The guide stretched to 0..1 between its 0.5th and 99.5th percentiles,
    rank-equalised to 8 bits (even resolution near and far), and its 1st to
    99th percentile range in the stretched units. One histogram does all
    three; sorting the pixels would take ten times as long."""
    lo, hi = float(guide.min()), float(guide.max())
    q = ((guide - lo) * ((bins - 1) / max(hi - lo, 1e-6))).astype(np.int32)
    cdf = np.cumsum(np.bincount(q.ravel(), minlength=bins)).astype(np.float64)
    cdf /= cdf[-1]

    def at(share: float) -> float:
        return lo + float(np.searchsorted(cdf, share)) / (bins - 1) * (hi - lo)

    a, b = at(0.005), at(0.995)
    width = max(b - a, 1e-6)
    stretched = ((guide - a) / width).astype(np.float32)
    ranks = np.clip(cdf * 255 + 0.5, 0, 255).astype(np.uint8)[q]
    return stretched, ranks, (at(0.99) - at(0.01)) / width


def _snap_and_smooth(d: Disparity, guide: npt.NDArray[np.float32], r: Refinement) -> Disparity:
    """In the matcher's step band each pixel takes the near or the far
    disparity, whichever side the guide puts it on. Elsewhere the disparity is
    smoothed within the guide's surfaces."""
    stretched, ranks, spread = _guide_maps(guide)
    lo, hi = _span(d, r.radius)
    lo = np.minimum(lo, np.float32(1e6))
    band = (d > 0) & (hi - lo > r.step * lo)
    g_lo = np.asarray(cv2.erode(stretched, _box(r.radius)), np.float32)
    g_hi = np.asarray(cv2.dilate(stretched, _box(r.radius)), np.float32)
    guide_has_step = (g_hi - g_lo) > r.guide_step * spread
    wide_lo, wide_hi = _span(d, 2 * r.radius)
    wide_lo = np.minimum(wide_lo, np.float32(1e6))
    middle = band & (wide_hi - wide_lo < r.grow * (hi - lo))
    snap = band & (guide_has_step | (cv2.dilate(middle.astype(np.uint8), _box(r.radius)) > 0))
    near = np.where(guide_has_step, stretched > 0.5 * (g_lo + g_hi), hi - d < d - lo)
    snapped = np.where(snap, np.where(near, hi, lo), d).astype(np.float32)
    # Snapped pixels are already right, and would pull their side's
    # disparity across the step.
    weight = (cv2.dilate(snap.astype(np.uint8), _K3) == 0).astype(np.float32) + np.float32(1e-3)
    num = cv2.ximgproc.fastGlobalSmootherFilter(ranks, snapped * weight, r.smooth, r.smooth_guide)
    den = cv2.ximgproc.fastGlobalSmootherFilter(ranks, weight, r.smooth, r.smooth_guide)
    smoothed = np.asarray(num, np.float32) / np.maximum(np.asarray(den, np.float32), 1e-4)
    return np.where(snap, snapped, smoothed).astype(np.float32)


def _fill_far_side(d: Disparity, r: Refinement) -> Disparity:
    """The matcher reads the background right beside a near object too far
    (and blends it); further out it's right. Far-side pixels within
    fill_radius of a strong step take the disparity of the nearest pixel
    outside that zone."""
    valid = d > 0
    low = np.where(valid, d, np.float32(0))
    high = np.where(valid, d, np.float32(np.inf))
    beside = valid & _strong(d, np.asarray(cv2.dilate(low, _K3), np.float32), r)
    if not beside.any():
        return d
    reach = _box(r.fill_radius)
    zone = cv2.dilate(beside.astype(np.uint8), reach) > 0
    # Between the nearest and the farthest disparity around: under it is the
    # far side.
    near_side = np.asarray(cv2.dilate(low, reach), np.float32)
    far_side = np.minimum(np.asarray(cv2.erode(high, reach), np.float32), np.float32(1e6))
    middle = np.sqrt(far_side * near_side)
    source = valid & ~zone
    distance, nearest = cv2.distanceTransformWithLabels(
        (~source).astype(np.uint8), cv2.DIST_L2, 5, labelType=cv2.DIST_LABEL_PIXEL
    )
    table = np.zeros(int(nearest.max()) + 1, np.float32)
    table[nearest[source]] = np.asarray(cv2.medianBlur(d, 5), np.float32)[source]
    fill = table[nearest]
    take = (
        zone & valid & (d < middle) & (distance <= 3 * r.fill_radius) & (fill > 0) & (fill < middle)
    )
    out = d.copy()
    out[take] = fill[take]
    # Neighbouring pixels can take different sources. Averaging among the
    # filled ones hides the seams.
    taken = take.astype(np.float32)
    mean = cv2.blur(out * taken, (5, 5)) / np.maximum(cv2.blur(taken, (5, 5)), 1e-6)
    out[take] = np.asarray(mean, np.float32)[take]
    return out


def _fill_patches(d: Disparity, r: Refinement) -> Disparity:
    """Small patches unlike everything around them take the median disparity
    around them: the far one where they sit on a strong step, since the
    background runs on behind whatever is in front."""
    # Equal steps of patch_diff in ratio are 16 apart, which is what
    # filterSpeckles compares.
    levels = np.round(np.log(np.maximum(d, 1e-3)) * (16 / np.log1p(r.patch_diff))).astype(np.int16)
    levels[d <= 0] = -30000
    kept = levels.copy()
    cv2.filterSpeckles(kept, -32000, r.patch_size, 16)
    patch = (kept == -32000) & (d > 0)
    if not patch.any():
        return d
    count, labels = cv2.connectedComponents(patch.astype(np.uint8), connectivity=8)
    around = ~patch & (d > 0)
    _, nearest = cv2.distanceTransformWithLabels(
        (~around).astype(np.uint8), cv2.DIST_L2, 3, labelType=cv2.DIST_LABEL_PIXEL
    )
    table = np.zeros(int(nearest.max()) + 1, np.float32)
    table[nearest[around]] = d[around]
    ys, xs = np.nonzero(patch)
    # Each patch pixel's nearest disparity outside the patch.
    group, value = labels[ys, xs], table[nearest[ys, xs]]
    lowest = np.full(count, np.inf, np.float32)
    np.minimum.at(lowest, group, value)
    highest = np.zeros(count, np.float32)
    np.maximum.at(highest, group, value)
    # A label with no pixels (the background's) keeps inf and 0.
    lowest = np.minimum(lowest, np.float32(1e6))
    on_step = _strong(lowest, highest, r)
    counts = ~on_step[group] | (value < np.sqrt(lowest * highest)[group])
    group, value = group[counts], value[counts]
    if not len(value):
        return d
    # The median of each patch's values: sort by patch, then by value.
    order = np.lexsort((value, group))
    group, value = group[order], value[order]
    ids = np.arange(count)
    start = np.searchsorted(group, ids)
    size = np.searchsorted(group, ids, side="right") - start
    median = np.where(size > 0, value[np.minimum(start + size // 2, len(value) - 1)], 0)
    out = d.copy()
    fill = median[labels[ys, xs]].astype(np.float32)
    out[ys[fill > 0], xs[fill > 0]] = fill[fill > 0]
    return out


def _outline(d: Disparity, r: Refinement) -> Mask:
    """The far-side pixel beside each strong step, without the short scraps."""
    lo, hi = _span(d, 1)
    edge = (d > 0) & _strong(lo, hi, r) & (d - lo < hi - d)
    count, labels, stats, _ = cv2.connectedComponentsWithStats(
        edge.astype(np.uint8), connectivity=8
    )
    keep = np.zeros(count, np.bool_)
    keep[1:] = stats[1:, cv2.CC_STAT_AREA] >= r.outline_length
    return np.asarray(keep[labels], np.bool_)


def refine(
    disparity: Disparity, guide: npt.NDArray[np.float32], settings: Refinement | None = None
) -> tuple[Disparity, Mask]:
    """disparity with hard, well-placed depth steps and smooth surfaces, and
    the pixels to flag INVALID_EDGE: a line one pixel wide on the far side of
    each strong step.

    Both maps are WORK_WIDTH across. guide is larger where the scene is
    nearer, in any units. Disparities of 0 or less are no match and stay as
    they are.
    """
    r = settings or Refinement()
    d = _snap_and_smooth(np.asarray(disparity, np.float32), np.asarray(guide, np.float32), r)
    for _ in range(r.rounds):
        d = _fill_patches(_fill_far_side(d, r), r)
    return d, _outline(d, r) if r.outline else np.zeros(d.shape, np.bool_)
