"""Depth from a rectified stereo pair, and the files Krill stores it in.

Each frame's depth is two 8- and 16-bit grayscale PNGs at ``scale`` times the
frame's size (half, so 960x540 for 1920x1080 frames):

- ``videos/{id}/depth/{idx:06d}.png``: 16-bit depth along the left eye's
  optical axis (Z, not range) in millimetres, 0 where invalid.
- ``videos/{id}/depth-mask/{idx:06d}.png``: 8-bit, 0 where depth is valid,
  else the INVALID_* bits saying why.

Depth pixel (i, j) covers frame pixels [i/scale, (i+1)/scale) across and
[j/scale, (j+1)/scale) down, so frame pixel (x, y) reads depth pixel
(floor(x*scale), floor(y*scale)). ``videos/{id}/depth.json`` records the scale,
the focal length and baseline it came from, the settings, and the camera
profile version.
"""

from dataclasses import dataclass

import cv2
import numpy as np
import numpy.typing as npt

# The right eye never sees the leftmost num_disparities/scale columns of the
# left one, so nothing there can be matched.
INVALID_STRIP = 1
# The camera housing covers the left eye there, or covers where the right eye
# would see the point.
INVALID_HOUSING = 2
# The WLS filter's confidence is below min_confidence. Streaks it smooths
# across featureless water and surface reflections land here.
INVALID_LOW_CONFIDENCE = 4
# No disparity, or one too small for the depth to fit in 16 bits.
INVALID_NO_MATCH = 8
# With a Stabilizer: the pixel's disparity hasn't held for min_hits frames.
# Junk on featureless water and surface reflections jumps around from frame
# to frame; the floor and props stay put.
INVALID_UNSTABLE = 16
# With neural_depth: the far side of a depth step, one pixel wide. A learned
# matcher blends the two depths there, and the right eye mostly can't see it
# past the nearer thing anyway.
INVALID_EDGE = 32

MAX_DEPTH_MM = 65535

# How many times the median depth of a SAM mask a pixel must be to be cut
# from it. Stereo often reads a plain, dark face of the object itself (a
# gate bar's underside) as the floor behind it, and lower cuts take those
# faces off.
FAR = 3.0
# A mask needs this many pixels with valid depth, and this share of its
# pixels, before its median is trusted.
MIN_TRIM_PIXELS = 50
MIN_TRIM_SHARE = 0.2


@dataclass(frozen=True)
class Settings:
    scale: float = 0.5
    num_disparities: int = 96
    block_size: int = 7
    wls_lambda: float = 8000.0
    wls_sigma: float = 1.2
    # The confidence map is close to 0 or 255 almost everywhere, so any
    # cut between those keeps about the same pixels.
    min_confidence: float = 128.0
    # Disparities under this many frame pixels count as no match.
    min_disparity: float = 0.5


DepthMm = npt.NDArray[np.uint16]
Flags = npt.NDArray[np.uint8]
Image = npt.NDArray[np.uint8]


@dataclass(frozen=True)
class Stabilization:
    """How a Stabilizer fuses depth over a video's frames."""

    # A frame's disparity agrees with the fused one within this share, or
    # within tolerance_px frame pixels, whichever is more. Far away, the
    # matcher's subpixel noise is more than any share worth using.
    tolerance: float = 0.1
    tolerance_px: float = 0.0
    # Frames of agreement before a pixel's depth is valid. Fitted on the gate
    # clip with Settings.min_confidence 0: the history filters what the WLS
    # confidence cut otherwise would.
    min_hits: int = 2
    # The fused disparity averages at most this many frames, so it can follow
    # slow changes.
    max_weight: int = 8
    # A valid pixel the matcher loses keeps its fused depth this many frames.
    max_age: int = 4
    # Average agreeing frames' disparities. Off, a matched pixel shows this
    # frame's disparity and the history only decides whether it's valid: no
    # lag when the camera moves toward or away from what it sees, which a 2D
    # flow warp can't follow.
    blend: bool = True


class Stabilizer:
    """Fuses each frame's disparity with the last frames', which optical flow
    between the left images carries into the current frame. Feed it a video's
    frames in order through compute(..., stabilizer=)."""

    def __init__(self, settings: Stabilization | None = None) -> None:
        self.s = settings or Stabilization()
        self.flow = cv2.DISOpticalFlow.create(cv2.DISOPTICAL_FLOW_PRESET_FAST)
        self.gray: Image | None = None
        self.disparity: npt.NDArray[np.float32] = np.zeros((0, 0), np.float32)
        self.weight: npt.NDArray[np.float32] = np.zeros((0, 0), np.float32)
        self.hits: npt.NDArray[np.float32] = np.zeros((0, 0), np.float32)
        self.age: npt.NDArray[np.float32] = np.zeros((0, 0), np.float32)

    def update(
        self, gray: Image, disparity: npt.NDArray[np.float32], seen: npt.NDArray[np.bool_]
    ) -> tuple[npt.NDArray[np.float32], npt.NDArray[np.bool_], npt.NDArray[np.bool_]]:
        """The fused disparity, where it's valid, and where it was carried over
        from earlier frames without a match in this one. seen is where this
        frame's disparity counts."""
        s = self.s
        h, w = gray.shape
        if self.gray is None or self.gray.shape != gray.shape:
            prev_d = np.zeros((h, w), np.float32)
            prev_w = prev_h = prev_a = np.zeros((h, w), np.float32)
        else:
            # Where each pixel of this frame was in the last one.
            flow = self.flow.calc(gray, self.gray, np.zeros((h, w, 2), np.float32))
            xs, ys = np.meshgrid(np.arange(w, dtype=np.float32), np.arange(h, dtype=np.float32))
            mx, my = xs + flow[..., 0], ys + flow[..., 1]

            def warp(a: npt.NDArray[np.float32]) -> npt.NDArray[np.float32]:
                return np.asarray(
                    cv2.remap(a, mx, my, cv2.INTER_NEAREST, borderValue=0), np.float32
                )

            prev_d, prev_w, prev_h, prev_a = (
                warp(a) for a in (self.disparity, self.weight, self.hits, self.age)
            )
        known = prev_w > 0
        agree = (
            seen
            & known
            & (np.abs(disparity - prev_d) <= np.maximum(s.tolerance * prev_d, s.tolerance_px))
        )
        # A frame that disagrees starts the pixel over, so something new in
        # view (a prop the camera turns to) isn't held back by what was there.
        fresh = seen & ~agree
        lost = ~seen & known & (prev_a < s.max_age)

        d = np.zeros((h, w), np.float32)
        wt = np.zeros((h, w), np.float32)
        hits = np.zeros((h, w), np.float32)
        age = np.zeros((h, w), np.float32)
        d[agree] = (
            (prev_d[agree] * prev_w[agree] + disparity[agree]) / (prev_w[agree] + 1)
            if s.blend
            else disparity[agree]
        )
        wt[agree] = np.minimum(prev_w[agree] + 1, s.max_weight)
        hits[agree] = prev_h[agree] + 1
        d[lost], hits[lost], wt[lost] = prev_d[lost], prev_h[lost], prev_w[lost]
        age[lost] = prev_a[lost] + 1
        d[fresh], wt[fresh], hits[fresh] = disparity[fresh], 1, 1

        self.gray, self.disparity, self.weight, self.hits, self.age = gray, d, wt, hits, age
        return d, (wt > 0) & (hits >= s.min_hits), lost


def size(width: int, height: int, scale: float) -> tuple[int, int]:
    """The depth image's size for frames of width x height."""
    return int(width * scale), int(height * scale)


def compute(
    left: Image,
    right: Image,
    focal_length: float,
    baseline_m: float,
    settings: Settings,
    housing_left: Image | None = None,
    housing_right: Image | None = None,
    stabilizer: Stabilizer | None = None,
) -> tuple[DepthMm, Flags, npt.NDArray[np.float32]]:
    """Depth in millimetres, why each pixel is invalid, and the WLS confidence,
    for a rectified pair of BGR frames.

    focal_length is in frame pixels. The housing masks are frame-sized and
    nonzero where the housing covers that eye. With a stabilizer, the depth is
    fused with the frames it was given before.
    """
    s = settings
    h, w = left.shape[:2]
    dw, dh = size(w, h, s.scale)
    small_l = cv2.resize(left, (dw, dh), interpolation=cv2.INTER_AREA)
    small_r = cv2.resize(right, (dw, dh), interpolation=cv2.INTER_AREA)
    gray_l = cv2.cvtColor(small_l, cv2.COLOR_BGR2GRAY)
    gray_r = cv2.cvtColor(small_r, cv2.COLOR_BGR2GRAY)

    bs = s.block_size
    matcher = cv2.StereoSGBM.create(
        minDisparity=0,
        numDisparities=s.num_disparities,
        blockSize=bs,
        P1=8 * 3 * bs * bs,
        P2=32 * 3 * bs * bs,
        disp12MaxDiff=1,
        uniquenessRatio=10,
        speckleWindowSize=200,
        speckleRange=2,
        mode=cv2.STEREO_SGBM_MODE_SGBM_3WAY,
    )
    right_matcher = cv2.ximgproc.createRightMatcher(matcher)
    disp_l = matcher.compute(gray_l, gray_r)
    disp_r = right_matcher.compute(gray_r, gray_l)
    wls = cv2.ximgproc.createDisparityWLSFilter(matcher)
    wls.setLambda(s.wls_lambda)
    wls.setSigmaColor(s.wls_sigma)
    filtered = wls.filter(disp_l, small_l, disparity_map_right=disp_r)
    confidence = np.asarray(wls.getConfidenceMap(), np.float32)

    # SGBM's disparities are in 1/16 pixel at the depth image's scale.
    disparity = filtered.astype(np.float32) / 16.0 / s.scale
    flags = np.zeros((dh, dw), np.uint8)
    flags[:, : int(s.num_disparities)] |= INVALID_STRIP
    flags[confidence < s.min_confidence] |= INVALID_LOW_CONFIDENCE
    return (
        *finish(
            disparity,
            flags,
            np.asarray(gray_l, np.uint8),
            focal_length,
            baseline_m,
            s,
            housing_left,
            housing_right,
            stabilizer,
        ),
        confidence,
    )


def finish(
    disparity: npt.NDArray[np.float32],
    flags: Flags,
    gray: Image,
    focal_length: float,
    baseline_m: float,
    settings: Settings,
    housing_left: Image | None = None,
    housing_right: Image | None = None,
    stabilizer: Stabilizer | None = None,
) -> tuple[DepthMm, Flags]:
    """Depth in millimetres and the finished flags from a matcher's disparity
    and the flags it set, whichever matcher it was.

    disparity is in frame pixels at the depth image's size, gray the left
    frame at that size. Adds INVALID_NO_MATCH and INVALID_HOUSING, and runs
    the stabilizer.
    """
    s = settings
    dh, dw = disparity.shape
    min_disparity = max(s.min_disparity, focal_length * baseline_m * 1000 / MAX_DEPTH_MM)
    flags[~(disparity > min_disparity)] |= INVALID_NO_MATCH
    if housing_left is not None:
        flags[_shrink(housing_left, dw, dh)] |= INVALID_HOUSING
    if housing_right is not None:
        flags[_seen_in(_shrink(housing_right, dw, dh), disparity * s.scale)] |= INVALID_HOUSING
    if stabilizer is not None:
        fixed = (flags & (INVALID_STRIP | INVALID_HOUSING)) != 0
        disparity, stable, carried = stabilizer.update(gray, disparity, flags == 0)
        # Matching flags only hold where this frame's match is what's shown.
        flags[carried] &= np.uint8(0xFF ^ (INVALID_LOW_CONFIDENCE | INVALID_NO_MATCH))
        flags[~stable & ~fixed & (flags == 0)] |= INVALID_UNSTABLE
        flags[~(disparity > min_disparity) & ~fixed & (flags == 0)] |= INVALID_NO_MATCH

    depth = np.zeros((dh, dw), np.uint16)
    valid = flags == 0
    depth[valid] = np.rint(focal_length * baseline_m * 1000 / disparity[valid]).astype(np.uint16)
    return depth, flags


def _shrink(mask: Image, width: int, height: int) -> npt.NDArray[np.bool_]:
    """A depth pixel is covered when any frame pixel in it is."""
    return np.asarray(
        cv2.resize((mask > 0).astype(np.uint8), (width, height), interpolation=cv2.INTER_AREA) > 0
    )


def _seen_in(
    mask: npt.NDArray[np.bool_], disparity: npt.NDArray[np.float32]
) -> npt.NDArray[np.bool_]:
    """Left pixels whose match in the right eye, disparity pixels to the left,
    falls in mask."""
    h, w = mask.shape
    xs = np.arange(w, dtype=np.float32)[None, :] - np.maximum(disparity, 0)
    cols = np.clip(np.rint(xs), 0, w - 1).astype(np.intp)
    rows = np.broadcast_to(np.arange(h)[:, None], (h, w))
    return np.asarray(mask[rows, cols])


def trim(
    mask: npt.NDArray[np.bool_],
    depth: DepthMm,
    flags: Flags,
    far: float = FAR,
) -> npt.NDArray[np.bool_]:
    """mask without what SAM spilled onto a far wall or the water surface
    behind the object: the pixels whose valid depth is more than far times
    the mask's median valid depth, and then every separate part of the mask
    with no valid depth nearer than that.

    Stereo finds no depth on most of the water surface, so a spill there
    shows as a part of the mask with none, cut off from the object or left
    when its far pixels go. mask may be any size; depth and flags cover the
    same frame. A mask with too little valid depth to say where the object
    is comes back whole.
    """
    h, w = mask.shape
    dh, dw = depth.shape
    rows = np.minimum(((np.arange(h) + 0.5) * dh / h).astype(np.intp), dh - 1)
    cols = np.minimum(((np.arange(w) + 0.5) * dw / w).astype(np.intp), dw - 1)
    z = depth[np.ix_(rows, cols)]
    valid = mask & (flags[np.ix_(rows, cols)] == 0) & (z > 0)
    n = int(np.count_nonzero(valid))
    if n < MIN_TRIM_PIXELS or n < MIN_TRIM_SHARE * np.count_nonzero(mask):
        return mask
    beyond = valid & (z > far * float(np.median(z[valid])))
    near = valid & ~beyond
    # A spill runs in from the mask's edge, through its own pixels without
    # valid depth. Far pixels walled in by near ones are holes the object is
    # seen through or bad matches on it, and cutting them changes nothing but
    # where flow looks for features.
    rest = mask & ~near
    _, regions = cv2.connectedComponents(rest.astype(np.uint8), connectivity=8)
    outside = cv2.dilate((~mask).astype(np.uint8), np.ones((3, 3), np.uint8)) > 0
    edge = np.unique(regions[rest & outside])
    beyond &= np.isin(regions, edge[edge > 0])
    _, parts = cv2.connectedComponents((mask & ~beyond).astype(np.uint8), connectivity=8)
    held = np.unique(parts[near])
    return np.asarray(np.isin(parts, held[held > 0]), np.bool_)


def load_mask(png: bytes) -> Image | None:
    """A housing mask from its PNG, or None when there is none."""
    if not png:
        return None
    mask = cv2.imdecode(np.frombuffer(png, np.uint8), cv2.IMREAD_GRAYSCALE)
    if mask is None:
        raise ValueError("housing mask is not a valid image")
    return np.asarray(mask, np.uint8)


def encode(depth: DepthMm, flags: Flags) -> tuple[bytes, bytes]:
    """The depth and mask PNGs."""
    ok_d, d = cv2.imencode(".png", depth)
    ok_m, m = cv2.imencode(".png", flags)
    if not (ok_d and ok_m):
        raise ValueError("could not encode depth")
    return d.tobytes(), m.tobytes()


def decode(depth_png: bytes, mask_png: bytes | None = None) -> tuple[DepthMm, Flags]:
    """Depth in millimetres and the invalid flags from stored PNGs. Without
    the mask, the flags only say which pixels have no depth."""
    depth = cv2.imdecode(np.frombuffer(depth_png, np.uint8), cv2.IMREAD_UNCHANGED)
    if depth is None or depth.dtype != np.uint16 or depth.ndim != 2:
        raise ValueError("depth is not a 16-bit grayscale PNG")
    mm = np.asarray(depth, np.uint16)
    if mask_png is None:
        return mm, np.where(mm == 0, INVALID_NO_MATCH, 0).astype(np.uint8)
    flags = cv2.imdecode(np.frombuffer(mask_png, np.uint8), cv2.IMREAD_UNCHANGED)
    if flags is None or flags.dtype != np.uint8 or flags.shape != mm.shape:
        raise ValueError("depth mask is not an 8-bit grayscale PNG the depth's size")
    return mm, np.asarray(flags, np.uint8)
