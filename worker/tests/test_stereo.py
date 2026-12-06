from collections.abc import Iterable, Iterator, Sequence
from pathlib import Path
from typing import cast

import cv2
import numpy as np
import pytest
from krill.v1 import annotation_pb2, worker_pb2

from krill_worker.api import Api
from krill_worker.main import right_eye_box, run_stereo
from krill_worker.prelabelers import Frame
from krill_worker.stereo import (
    Dropped,
    Found,
    Rect,
    carry_keypoints,
    compare,
    disparity,
    find,
    to_gray,
)
from krill_worker.track import Box, BoxPrompt, Embedding, Mask, Prompt

H, W = 240, 400
# Background and object disparities, in pixels.
FAR, NEAR = 6, 31
# The object in the left eye.
OBJECT: Rect = (180, 70, 280, 170)


def texture(h: int, w: int, seed: int) -> Frame:
    rng = np.random.default_rng(seed)
    noise = rng.integers(0, 256, (h, w, 3), dtype=np.uint8)
    return np.asarray(cv2.GaussianBlur(noise, (5, 5), 0), dtype=np.uint8)


def rect_mask(r: Rect) -> Mask:
    m = np.zeros((H, W), bool)
    m[r[1] : r[3], max(0, r[0]) : max(0, r[2])] = True
    return m


def scene(obj: Rect = OBJECT, near: int = NEAR) -> tuple[Frame, Frame]:
    """A textured object at disparity near in front of a background at FAR."""
    back = texture(H, W + FAR, 1)
    thing = texture(obj[3] - obj[1], obj[2] - obj[0], 2)
    left = back[:, :W].copy()
    right = back[:, FAR:].copy()
    x0, y0, x1, y1 = obj
    left[y0:y1, x0:x1] = thing
    r0 = x0 - near
    right[y0:y1, max(0, r0) : x1 - near] = thing[:, max(0, -r0) :]
    return left, right


def shifted(r: Rect, d: int) -> Rect:
    return r[0] - d, r[1], r[2] - d, r[3]


def iou(a: Rect, b: Rect) -> float:
    return float((rect_mask(a) & rect_mask(b)).sum() / (rect_mask(a) | rect_mask(b)).sum())


def test_disparity_is_found_along_the_rows() -> None:
    left, right = scene()
    d, score = disparity(to_gray(left), to_gray(right), OBJECT)
    assert d == pytest.approx(NEAR, abs=0.5)
    assert score > 0.9


def test_disparity_of_an_object_past_the_right_eyes_edge() -> None:
    obj = (20, 70, 120, 170)
    left, right = scene(obj, 45)
    d, _ = disparity(to_gray(left), to_gray(right), obj)
    assert d == pytest.approx(45, abs=1)


def test_one_object_in_both_eyes_is_found() -> None:
    res = compare(rect_mask(OBJECT), rect_mask(shifted(OBJECT, NEAR)), OBJECT, NEAR + 2)
    assert isinstance(res, Found)
    assert (res.shift_at(OBJECT[0]), res.shift_at(OBJECT[2])) == (NEAR, NEAR)


def test_an_object_turned_away_moves_less_on_its_far_side() -> None:
    x0, y0, x1, y1 = OBJECT
    res = compare(rect_mask(OBJECT), rect_mask((x0 - NEAR, y0, x1 - NEAR + 8, y1)), OBJECT, NEAR)
    assert isinstance(res, Found)
    assert res.shift_at(x0) == pytest.approx(NEAR)
    assert res.shift_at(x1) == pytest.approx(NEAR - 8)


def test_an_object_cut_by_the_right_eyes_edge_is_found() -> None:
    obj = (20, 70, 120, 170)
    res = compare(rect_mask(obj), rect_mask(shifted(obj, 45)), obj, 45)
    assert res == Found(45.0)


def test_an_object_cut_by_the_left_eyes_edge_widens_in_the_right() -> None:
    # The object runs on past the left eye's right edge, to 430.
    obj = (330, 70, W, 170)
    res = compare(rect_mask(obj), rect_mask((310, 70, W, 170)), obj, 20)
    assert res == Found(20.0, right_edge=W)
    box = right_eye_box(annotation_pb2.Box(x=330 / W, y=0.3, width=70 / W, height=0.4), res, (H, W))
    assert (box.x, box.width) == pytest.approx((310 / W, 90 / W))


@pytest.mark.parametrize(
    ("right", "reason"),
    [
        (None, "no object"),
        # Another object, lower down.
        ((150, 100, 250, 200), "rows"),
        # Half of the object.
        ((150, 70, 200, 170), "width"),
        # Its neighbour, the same size, further left than the pixels matched.
        ((100, 70, 200, 170), "off"),
    ],
)
def test_masks_of_different_things_drop_the_box(right: Rect | None, reason: str) -> None:
    res = compare(rect_mask(OBJECT), None if right is None else rect_mask(right), OBJECT, NEAR)
    assert isinstance(res, Dropped)
    assert reason in res.reason


def test_masks_of_different_shapes_drop_the_box() -> None:
    # A triangle with the object's bounds.
    x0, y0, x1, y1 = shifted(OBJECT, NEAR)
    triangle = np.zeros((H, W), np.uint8)
    cv2.fillPoly(triangle, [np.array([[x0, y1 - 1], [x1 - 1, y1 - 1], [x0, y0]], np.int32)], 1)
    res = compare(rect_mask(OBJECT), triangle.astype(bool), OBJECT, NEAR)
    assert isinstance(res, Dropped)
    assert "shapes" in res.reason


def test_a_left_mask_of_something_else_drops_the_box() -> None:
    res = compare(rect_mask((180, 70, 200, 90)), rect_mask((150, 70, 170, 90)), OBJECT, NEAR)
    assert isinstance(res, Dropped)
    assert "left mask" in res.reason


def test_keypoints_move_by_their_own_disparity() -> None:
    left, right = scene()
    # Visible on the object a little nearer than its middle, hidden, and
    # unlabeled.
    points = np.array([[200.0, 90, 2], [250, 150, 1], [0, 0, 0]])
    moved = carry_keypoints(to_gray(left), to_gray(right), points, Found(NEAR - 4))
    assert moved is not None
    assert moved[0, 0] == pytest.approx(200 - NEAR, abs=0.5)
    assert moved[1].tolist() == [250 - NEAR + 4, 150, 1]
    assert moved[2].tolist() == [0, 0, 0]
    assert moved[:, 1].tolist() == points[:, 1].tolist()


def test_a_keypoint_far_behind_the_object_drops_the_box() -> None:
    left, right = scene()
    points = np.array([[200.0, 90, 2], [100, 120, 2]])
    assert carry_keypoints(to_gray(left), to_gray(right), points, Found(NEAR)) is None


def test_a_keypoint_on_blank_pixels_drops_the_box() -> None:
    left, right = scene()
    left[80:120, 190:230] = 128
    right[80:120, 190 - NEAR : 230 - NEAR] = 128
    points = np.array([[210.0, 100, 2]])
    assert carry_keypoints(to_gray(left), to_gray(right), points, Found(NEAR)) is None


class StereoTracker:
    """SAM that finds the object in either eye when the prompt mostly covers
    it, and nothing otherwise."""

    model_id = "facebook/sam2.1-hiera-small"
    supports_exemplars = False

    def __init__(self, left: Frame) -> None:
        self.left = left

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]:
        obj = OBJECT if np.array_equal(frame, self.left) else shifted(OBJECT, NEAR)
        out: list[Mask | None] = []
        for p in prompts:
            assert isinstance(p, BoxPrompt)
            x, y, w, h = p.box
            r = (round(x * W), round(y * H), round((x + w) * W), round((y + h) * H))
            out.append(rect_mask(obj) if iou(r, obj) > 0.5 else None)
        return out

    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]:
        raise AssertionError("not called")

    def features(self, frame: Frame) -> Embedding:
        raise AssertionError("not called")

    def find_similar(self, frame: Frame, box: Box) -> list[Box]:
        raise AssertionError("not called")

    def embed(self, frame: Frame) -> bytes:
        raise AssertionError("not called")

    def load_embedding(self, data: bytes) -> Embedding:
        raise AssertionError("not called")


def test_find_prompts_sam_where_the_pixels_matched() -> None:
    left, right = scene()
    tracker = StereoTracker(left)

    def segment(frame: Frame, rects: Sequence[Rect]) -> list[Mask | None]:
        return tracker.segment(
            frame, [BoxPrompt((a / W, b / H, (c - a) / W, (d - b) / H)) for a, b, c, d in rects]
        )

    found, blank = find(left, right, [OBJECT, (10, 10, 40, 40)], [None, None], segment)
    assert isinstance(found, Found)
    assert found.shift_at(OBJECT[0]) == NEAR
    assert isinstance(blank, Dropped)


class FakeApi:
    def __init__(self) -> None:
        self.reports: list[worker_pb2.ReportStereoRequest] = []

    def report_stereo(self, req: worker_pb2.ReportStereoRequest) -> None:
        self.reports.append(req)


def test_run_stereo_reports_every_box(tmp_path: Path) -> None:
    left, right = scene()
    urls = []
    for name, img in (("left", left), ("right", right)):
        path = tmp_path / f"{name}.png"
        cv2.imwrite(str(path), cv2.cvtColor(img, cv2.COLOR_RGB2BGR))
        urls.append(path.as_uri())
    x0, y0, x1, y1 = OBJECT
    box = annotation_pb2.Box(
        x=x0 / W,
        y=y0 / H,
        width=(x1 - x0) / W,
        height=(y1 - y0) / H,
        corners=[annotation_pb2.Point(x=x0 / W, y=y0 / H)] * 4,
        keypoints=[
            annotation_pb2.Keypoint(
                x=200 / W, y=90 / H, visibility=annotation_pb2.KEYPOINT_VISIBILITY_VISIBLE
            ),
            annotation_pb2.Keypoint(),
        ],
    )
    frame = worker_pb2.StereoFrame(
        frame_id=1,
        left_url=urls[0],
        right_url=urls[1],
        boxes=[
            worker_pb2.OrientBox(annotation_id=10, box=box),
            worker_pb2.OrientBox(
                annotation_id=11, box=annotation_pb2.Box(x=0.02, y=0.05, width=0.1, height=0.1)
            ),
        ],
    )
    api = FakeApi()

    run_stereo(cast(Api, api), StereoTracker(left), worker_pb2.StereoTask(id=3, frames=[frame]))

    assert api.reports[-1].done
    found, dropped = [m for r in api.reports for m in r.matches]
    assert found.annotation_id == 10
    assert found.disparity == pytest.approx(NEAR)
    assert found.box.x == pytest.approx((x0 - NEAR) / W)
    assert (found.box.y, found.box.width, found.box.height) == pytest.approx(
        (box.y, box.width, box.height)
    )
    assert all(c.x == pytest.approx((x0 - NEAR) / W) for c in found.box.corners)
    assert found.box.keypoints[0].x == pytest.approx((200 - NEAR) / W, abs=0.5 / W)
    assert found.box.keypoints[0].visibility == 2
    assert found.box.keypoints[1].visibility == 0
    assert dropped.annotation_id == 11
    assert dropped.dropped
    assert not dropped.HasField("box")
