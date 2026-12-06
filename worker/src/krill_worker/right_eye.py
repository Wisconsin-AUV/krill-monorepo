"""Checks tracking in the left eye against tracking in the right.

The right eye sees the object from 5 cm to the side, in frames that differ in
noise, glints and what's hidden, so tracking there goes wrong in different
places. The right eye's mask is warped into the left eye along its rows by the
left eye's stored depth and compared with the left eye's mask, and its
keypoints are moved into the left eye by the object's disparity and compared
with the left eye's. Where tracking has slid onto something else in one eye,
the two disagree.
"""

from collections import deque
from collections.abc import Iterable, Iterator
from dataclasses import dataclass
from typing import Protocol

import cv2
import numpy as np
import numpy.typing as npt

from krill_worker import depth
from krill_worker.keypoints import UNLABELED, Design, Keypoints, KeypointTracker, Schema, Segment
from krill_worker.prelabelers import Frame
from krill_worker.track import BoxPrompt, Embedding, Mask, Prompt, mask_box

# With fewer of the object's pixels having depth than this, its disparity is
# carried over from the last frame that had enough.
MIN_DEPTH_PIXELS = 50
# How far, in pixels, a left pixel's match in the right eye may land right of
# a nearer pixel's match before the nearer surface hides it from the right
# eye. Covers the depth's noise across one surface.
OCCLUSION_SLACK = 1.0

Disparity = npt.NDArray[np.float32]


class Tracker(Protocol):
    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]: ...


@dataclass(frozen=True)
class Stereo:
    """A rectified pair's focal length as a share of the frame's width, and
    the distance between its eyes in metres."""

    focal_length: float
    baseline_m: float


@dataclass(frozen=True)
class View:
    """The right eye's frame, and the left eye's depth and why it's invalid."""

    right: Frame
    mm: depth.DepthMm
    flags: depth.Flags


@dataclass(frozen=True)
class Check:
    """How the eyes compare on a frame. Either is None when it can't be told.

    masks is the IoU of the two eyes' masks. keypoints is how far apart the
    eyes put the keypoint they disagree on most, as a share of the frame's
    width.
    """

    masks: float | None = None
    keypoints: float | None = None


def disparity(
    view: View, stereo: Stereo, shape: tuple[int, ...]
) -> tuple[Disparity, npt.NDArray[np.bool_]]:
    """Each left pixel's disparity in pixels of a frame of shape, and where
    depth gave one."""
    h, w = shape[:2]
    mm = cv2.resize(view.mm, (w, h), interpolation=cv2.INTER_NEAREST)
    flags = cv2.resize(view.flags, (w, h), interpolation=cv2.INTER_NEAREST)
    valid = np.asarray((flags == 0) & (mm > 0))
    d = np.zeros((h, w), np.float32)
    d[valid] = stereo.focal_length * w * stereo.baseline_m * 1000 / mm[valid]
    return d, valid


def agreement(left: Mask, right: Mask | None, d: Disparity) -> float | None:
    """IoU of the left mask with the right one warped into the left eye by
    the disparity d, over the left pixels the right eye sees. None when it
    sees none of the left mask."""
    h, w = left.shape
    xs = np.arange(w, dtype=np.float32)[None, :] - d
    # The leftmost match of any pixel to the right of each one. A pixel whose
    # match lands right of that is behind a nearer surface in the right eye.
    nearer = np.full_like(xs, np.inf)
    nearer[:, :-1] = np.minimum.accumulate(xs[:, :0:-1], axis=1)[:, ::-1]
    cols = np.rint(xs).astype(np.intp)
    seen = (cols >= 0) & (cols < w) & (xs <= nearer + OCCLUSION_SLACK)
    if not (left & seen).any():
        return None
    if right is None:
        return 0.0
    warped = np.zeros((h, w), bool)
    rows = np.nonzero(seen)[0]
    warped[seen] = right[rows, cols[seen]]
    union = int(((left | warped) & seen).sum())
    return float((left & warped & seen).sum() / union)


def apart(left: Keypoints, right: Keypoints, disparity: float, width: int) -> float | None:
    """How far the right eye's keypoints, moved into the left eye, land from
    the left eye's at most, as a share of width."""
    both = (left[:, 2] > UNLABELED) & (right[:, 2] > UNLABELED)
    if not both.any():
        return None
    dx = right[both, 0] + disparity - left[both, 0]
    dy = right[both, 1] - left[both, 1]
    return float(np.hypot(dx, dy).max() / width)


class RightEye:
    """Tracks the object in the right eye beside the left, frame by frame.

    Tracking starts on the first frame where the left eye's mask has depth:
    the mask from that mask's box, and keypoints from the left eye's, each
    moved by the object's disparity. The right eye is then stepped on every
    frame, as the left is.
    """

    def __init__(
        self,
        tracker: Tracker,
        stereo: Stereo,
        schema: Schema | None = None,
        design: Design | None = None,
    ) -> None:
        self.tracker = tracker
        self.stereo = stereo
        self.schema = schema
        self.design = design
        self.frames: deque[tuple[Frame, Embedding | None]] = deque()
        self.masks: Iterator[Mask | None] | None = None
        self.keypoints: KeypointTracker | None = None
        # The object's median disparity on the last frame it had depth.
        self.object: float | None = None

    def step(
        self,
        left: Mask | None,
        points: Keypoints | None,
        view: View,
        segment: Segment | None = None,
    ) -> Check:
        """Compare the eyes on this frame, given the left eye's mask and the
        keypoints it reports. segment is SAM on the right eye's frame."""
        d, valid = disparity(view, self.stereo, view.right.shape)
        width = d.shape[1]
        if left is not None:
            on = left & valid
            if on.sum() >= MIN_DEPTH_PIXELS:
                self.object = float(np.median(d[on]))
        if self.masks is None:
            box = None if left is None else mask_box(left)
            if box is None or self.object is None:
                return Check()
            x, y, w, h = box
            prompt = BoxPrompt((x - self.object / width, y, w, h))
            self.masks = self.tracker.track(self.feed(), prompt)
            if self.schema is not None and points is not None:
                self.keypoints = KeypointTracker(self.schema, self.design, self.moved(points))
        self.frames.append((view.right, None))
        right = next(self.masks)
        theirs = None
        if self.keypoints is not None:
            theirs = self.keypoints.step(view.right, right, segment)
        if left is None or self.object is None or not left.any():
            return Check()
        # Pixels without depth are taken to be as far as the object, which is
        # what decides where its outline lands.
        masks = agreement(left, right, np.where(valid, d, np.float32(self.object)))
        keypoints = None
        if points is not None and theirs is not None:
            keypoints = apart(points, theirs, self.object, width)
        return Check(masks, keypoints)

    def anchor(self, labeled: Keypoints) -> None:
        """Carry on from keypoints a labeler placed in the left eye."""
        if self.keypoints is not None and self.object is not None:
            self.keypoints.anchor(self.moved(labeled))

    def moved(self, points: Keypoints) -> Keypoints:
        assert self.object is not None
        out = points.copy()
        out[:, 0] -= self.object
        return out

    def feed(self) -> Iterator[tuple[Frame, Embedding | None]]:
        while self.frames:
            yield self.frames.popleft()
