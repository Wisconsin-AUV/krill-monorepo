from collections.abc import Iterable, Iterator, Sequence
from pathlib import Path
from typing import cast

import cv2
import numpy as np
import numpy.typing as npt
import pytest
from krill.v1 import annotation_pb2, label_pb2, worker_pb2

from krill_worker import depth, right_eye
from krill_worker.api import Api
from krill_worker.keypoints import UNLABELED, VISIBLE
from krill_worker.main import run_track
from krill_worker.prelabelers import Frame
from krill_worker.track import Box, BoxPrompt, Embedding, Mask, Prompt

W, H = 400, 200
# Disparities in pixels of these frames.
NEAR, FAR = 30.0, 5.0


def rect(x0: int, x1: int, y0: int = 60, y1: int = 140) -> Mask:
    m = np.zeros((H, W), bool)
    m[y0:y1, x0:x1] = True
    return m


def scene(object_disparity: float = NEAR) -> npt.NDArray[np.float32]:
    d = np.full((H, W), FAR, np.float32)
    d[60:140, 150:250] = object_disparity
    return d


def test_masks_agree_once_the_right_one_is_moved_by_the_disparity() -> None:
    # Just left of the sign, the right eye sees the sign where the left eye
    # sees the floor behind it. That band is left out, or the right mask
    # would land on it.
    left = rect(150, 250)
    right = rect(150 - int(NEAR), 250 - int(NEAR))
    # Within OCCLUSION_SLACK of the hidden band, two columns still count.
    assert right_eye.agreement(left, right, scene()) == pytest.approx(100 / 102)


def test_masks_disagree_where_the_right_eye_slid_off() -> None:
    left = rect(150, 250)
    right = rect(150 - int(NEAR) + 50, 250 - int(NEAR) + 50)
    agreement = right_eye.agreement(left, right, scene())
    # Its right half lands on the floor, which moves less between the eyes,
    # so it covers 75 columns there: 50 shared of 125.
    assert agreement == pytest.approx(50 / 125)


def test_a_mask_the_right_eye_never_sees_cant_be_compared() -> None:
    assert right_eye.agreement(rect(0, 4), rect(0, 4), scene()) is None


def test_no_right_mask_disagrees() -> None:
    assert right_eye.agreement(rect(150, 250), None, scene()) == 0.0


def test_keypoints_apart_after_moving_by_the_disparity() -> None:
    left = np.array([[150.0, 60.0, VISIBLE], [250.0, 140.0, VISIBLE], [0, 0, UNLABELED]])
    right = left.copy()
    right[:, 0] -= NEAR
    assert right_eye.apart(left, right, NEAR, W) == pytest.approx(0.0)
    right[1, 1] += 12
    assert right_eye.apart(left, right, NEAR, W) == pytest.approx(12 / W)
    right[:, 2] = UNLABELED
    assert right_eye.apart(left, right, NEAR, W) is None


def frame(shift: int, offset: int = 0) -> Frame:
    """A textured floor FAR away with a red sign NEAR, seen by the left eye
    (shift 0) or the right (shift is how far each moves left there). offset
    moves the sign further, as if tracking had found it somewhere else."""
    rng = np.random.default_rng(0)
    floor = cv2.resize(
        rng.integers(0, 200, (H // 8, (W + 64) // 8), dtype=np.uint8),
        (W + 64, H),
        interpolation=cv2.INTER_NEAREST,
    )
    img = np.repeat(floor[:, :, None], 3, axis=2)
    f = int(FAR) if shift else 0
    out = np.ascontiguousarray(img[:, f : f + W])
    x0 = 150 - shift + offset
    out[60:140, x0 : x0 + 100] = (255, 0, 0)
    return out


def red(frame: Frame) -> Mask:
    r, g, b = (frame[:, :, i].astype(int) for i in range(3))
    return np.asarray((r > 200) & (g < 60) & (b < 60))


class SignTracker:
    """SAM that finds the red sign on whatever frame it's given, or, from
    the slip-th frame of the right eye on, the same-sized patch off to the
    side."""

    model_id = "facebook/sam2.1-hiera-small"
    supports_exemplars = False

    def __init__(self, slip: int | None = None) -> None:
        self.slip = slip
        self.prompts: list[Prompt] = []

    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]:
        self.prompts.append(prompt)
        right = len(self.prompts) == 2
        for i, (f, _) in enumerate(frames):
            m = red(f)
            if right and self.slip is not None and i >= self.slip:
                m = np.roll(m, 80, axis=1)
            yield m

    def features(self, frame: Frame) -> Embedding:
        return []

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]:
        return [red(frame) for _ in prompts]

    def find_similar(self, frame: Frame, box: Box) -> list[Box]:
        raise AssertionError("not called")

    def embed(self, frame: Frame) -> bytes:
        raise AssertionError("not called")

    def load_embedding(self, data: bytes) -> Embedding:
        raise AssertionError("not called")


class FakeApi:
    def __init__(self) -> None:
        self.tracks: list[worker_pb2.ReportTrackRequest] = []

    def report_track(self, req: worker_pb2.ReportTrackRequest) -> None:
        self.tracks.append(req)


FOCAL, BASELINE = 0.5, 0.05


def write(path: Path, img: npt.NDArray[np.uint8]) -> str:
    ok, data = cv2.imencode(path.suffix, img)
    assert ok
    path.write_bytes(data.tobytes())
    return path.as_uri()


def stereo_task(tmp: Path, frames: int, with_stereo: bool = True) -> worker_pb2.TrackTask:
    # Depth is stored at half the frames' size, as the depth task stores it.
    mm = np.zeros((H // 2, W // 2), np.uint16)
    d = scene()[::2, ::2]
    mm[:] = np.rint(FOCAL * W * BASELINE * 1000 / d)
    mm_png, mask_png = depth.encode(mm, np.zeros_like(mm, np.uint8))
    (tmp / "d.png").write_bytes(mm_png)
    (tmp / "m.png").write_bytes(mask_png)
    left = write(tmp / "l.png", np.asarray(cv2.cvtColor(frame(0), cv2.COLOR_RGB2BGR), np.uint8))
    right = write(
        tmp / "r.png", np.asarray(cv2.cvtColor(frame(int(NEAR)), cv2.COLOR_RGB2BGR), np.uint8)
    )
    corners = [(150, 60), (249, 60), (249, 139), (150, 139)]
    task = worker_pb2.TrackTask(
        id=1,
        box=annotation_pb2.Box(
            x=150 / W,
            y=60 / H,
            width=100 / W,
            height=80 / H,
            keypoints=[
                annotation_pb2.Keypoint(x=x / W, y=y / H, visibility=VISIBLE) for x, y in corners
            ],
        ),
        keypoint_count=4,
        quads=[label_pb2.KeypointQuad(corners=[0, 1, 2, 3])],
    )
    for i in range(frames):
        f = task.frames.add(id=i + 1, url=left)
        if with_stereo:
            f.right_url = right
            f.depth_url = (tmp / "d.png").as_uri()
            f.depth_mask_url = (tmp / "m.png").as_uri()
    if with_stereo:
        task.stereo.focal_length = FOCAL
        task.stereo.baseline_m = BASELINE
    return task


def test_tracking_in_both_eyes_reports_that_they_agree(tmp_path: Path) -> None:
    api = FakeApi()
    tracker = SignTracker()

    run_track(cast(Api, api), tracker, stereo_task(tmp_path, 3))

    # The right eye is prompted where the sign is there.
    prompt = tracker.prompts[1]
    assert isinstance(prompt, BoxPrompt)
    assert prompt.box == pytest.approx(((150 - NEAR) / W, 60 / H, 100 / W, 80 / H), abs=1 / W)
    boxes = [b for r in api.tracks for b in r.boxes]
    assert len(boxes) == 3
    for b in boxes:
        assert b.HasField("eyes")
        assert b.eyes.masks > 0.95
        assert b.eyes.keypoints * W < 3


def test_the_eyes_disagree_once_the_right_eye_slides_off(tmp_path: Path) -> None:
    api = FakeApi()

    run_track(cast(Api, api), SignTracker(slip=2), stereo_task(tmp_path, 4))

    boxes = [b for r in api.tracks for b in r.boxes]
    assert [b.eyes.masks > 0.95 for b in boxes] == [True, True, False, False]
    assert boxes[3].eyes.keypoints * W > 40


def test_tracking_without_stereo_reports_no_eyes(tmp_path: Path) -> None:
    api = FakeApi()
    tracker = SignTracker()

    run_track(cast(Api, api), tracker, stereo_task(tmp_path, 2, with_stereo=False))

    assert len(tracker.prompts) == 1
    boxes = [b for r in api.tracks for b in r.boxes]
    assert len(boxes) == 2
    assert not any(b.HasField("eyes") for b in boxes)
