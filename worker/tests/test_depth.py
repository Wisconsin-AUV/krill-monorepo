from collections.abc import Iterable, Iterator, Sequence
from typing import cast

import cv2
import numpy as np
import numpy.typing as npt
import pytest
from krill.v1 import annotation_pb2, worker_pb2

from krill_worker import depth, main
from krill_worker.api import Api
from krill_worker.prelabelers import Frame
from krill_worker.track import Box, Embedding, Mask, Prompt

W, H = 640, 360
F, B = 500.0, 0.05
# In frame pixels, so 20 at the default half scale.
SHIFT = 40


def textured(seed: int = 0) -> npt.NDArray[np.uint8]:
    rng = np.random.default_rng(seed)
    noise = rng.integers(0, 256, (H // 4, (W + SHIFT) // 4), dtype=np.uint8)
    gray = cv2.resize(noise, (W + SHIFT, H), interpolation=cv2.INTER_NEAREST)
    return np.asarray(cv2.cvtColor(gray, cv2.COLOR_GRAY2BGR), np.uint8)


def pair(unmatched: tuple[int, int] | None = None) -> tuple[npt.NDArray[np.uint8], ...]:
    """A wall SHIFT pixels of disparity away, optionally with a band of left
    columns that look different to each eye, like glints off the surface."""
    scene = textured()
    left, right = scene[:, :W].copy(), scene[:, SHIFT : W + SHIFT].copy()
    if unmatched is not None:
        a, b = unmatched
        left[:, a:b] = textured(1)[:, : b - a]
        right[:, a - SHIFT : b - SHIFT] = textured(2)[:, : b - a]
    return left, right


def test_depth_of_a_wall() -> None:
    left, right = pair()
    s = depth.Settings()
    mm, flags, _ = depth.compute(left, right, F, B, s)
    assert mm.shape == flags.shape == (H // 2, W // 2)
    assert (flags[:, : s.num_disparities] & depth.INVALID_STRIP).all()
    valid = flags == 0
    assert valid[:, s.num_disparities :].mean() > 0.9
    assert (mm[~valid] == 0).all()
    want = F * B * 1000 / SHIFT
    assert abs(float(np.median(mm[valid])) - want) < 0.02 * want


def test_stabilizer_waits_for_agreeing_frames() -> None:
    left, right = pair()
    s = depth.Settings()
    stab = depth.Stabilizer(depth.Stabilization(min_hits=3))
    first = [depth.compute(left, right, F, B, s, stabilizer=stab)[1] for _ in range(3)]
    inner = (slice(None), slice(s.num_disparities, None))
    assert (first[0][inner] & depth.INVALID_UNSTABLE).mean() > 0.9
    assert (first[2][inner] == 0).mean() > 0.9
    mm = depth.compute(left, right, F, B, s, stabilizer=stab)[0]
    want = F * B * 1000 / SHIFT
    assert abs(float(np.median(mm[mm > 0])) - want) < 0.02 * want


def test_stabilizer_keeps_depth_through_a_lost_frame() -> None:
    left, right = pair()
    s = depth.Settings()
    stab = depth.Stabilizer(depth.Stabilization(min_hits=2, max_age=1))
    for _ in range(2):
        depth.compute(left, right, F, B, s, stabilizer=stab)
    blank = np.full_like(right, 128)
    inner = (slice(None), slice(s.num_disparities, None))
    _, flags, _ = depth.compute(left, blank, F, B, s, stabilizer=stab)
    assert (flags[inner] == 0).mean() > 0.9
    _, flags, _ = depth.compute(left, blank, F, B, s, stabilizer=stab)
    assert (flags[inner] == 0).mean() < 0.1


def test_unmatched_band_is_invalid_not_filled() -> None:
    left, right = pair(unmatched=(380, 520))
    _, flags, _ = depth.compute(left, right, F, B, depth.Settings())
    band = flags[:, 205:250]
    assert (band != 0).mean() > 0.9
    assert (band & depth.INVALID_LOW_CONFIDENCE).any()


def test_housing_in_either_eye() -> None:
    left, right = pair()
    housing_left = np.zeros((H, W), np.uint8)
    housing_left[:, 560:] = 255
    housing_right = np.zeros((H, W), np.uint8)
    housing_right[:, 300:340] = 255
    _, flags, _ = depth.compute(left, right, F, B, depth.Settings(), housing_left, housing_right)
    covered = (flags & depth.INVALID_HOUSING) != 0
    assert covered[:, 280:].all()
    # The right eye sees left pixel x at x - SHIFT.
    assert covered[:, (300 + SHIFT) // 2 : (340 + SHIFT) // 2].mean() > 0.9
    assert not covered[:, 100:160].any()


def test_png_round_trip() -> None:
    mm = np.array([[0, 1234], [65535, 7]], np.uint16)
    flags = np.array([[depth.INVALID_STRIP | depth.INVALID_NO_MATCH, 0], [0, 0]], np.uint8)
    d, m = depth.encode(mm, flags)
    got_mm, got_flags = depth.decode(d, m)
    assert got_mm.dtype == np.uint16 and (got_mm == mm).all()
    assert (got_flags == flags).all()
    _, only = depth.decode(d)
    assert (only != 0).tolist() == [[True, False], [False, False]]


class FakeApi:
    def __init__(self) -> None:
        self.reports: list[worker_pb2.ReportDepthRequest] = []

    def report_depth(self, req: worker_pb2.ReportDepthRequest) -> None:
        self.reports.append(req)


def test_run_depth_uploads_both_pngs(monkeypatch: pytest.MonkeyPatch) -> None:
    left, right = pair()
    files = {
        "l": cv2.imencode(".jpg", left, [cv2.IMWRITE_JPEG_QUALITY, 95])[1].tobytes(),
        "r": cv2.imencode(".jpg", right, [cv2.IMWRITE_JPEG_QUALITY, 95])[1].tobytes(),
    }
    monkeypatch.setattr(main, "fetch", lambda url: files[url])
    put: dict[str, tuple[bytes, str]] = {}

    def upload(url: str, data: bytes, kind: str) -> None:
        put[url] = (data, kind)

    task = worker_pb2.DepthTask(
        id=7,
        frames=[
            worker_pb2.DepthFrame(
                id=1, left_url="l", right_url="r", depth_upload_url="d", mask_upload_url="m"
            )
        ],
        settings=worker_pb2.DepthSettings(
            scale=0.5,
            num_disparities=96,
            block_size=7,
            wls_lambda=8000,
            wls_sigma=1.2,
            min_confidence=128,
        ),
        focal_length=F,
        baseline_m=B,
    )
    api = FakeApi()
    main.run_depth(cast(Api, api), task, upload)
    assert [r.task_id for r in api.reports] == [7]
    mm, flags = depth.decode(put["d"][0], put["m"][0])
    assert put["d"][1] == "image/png"
    assert mm.shape == (H // 2, W // 2)
    assert (flags == 0).mean() > 0.5


# A 960x540 depth map of an object 1 m away in front of a wall 5 m away, for
# masks the worker's 1024x576 frames give.
DW, DH = 960, 540
MW, MH = 1024, 576


def scene() -> tuple[npt.NDArray[np.uint16], npt.NDArray[np.uint8]]:
    mm = np.full((DH, DW), 5000, np.uint16)
    mm[150:400, 300:600] = 1000
    return mm, np.zeros((DH, DW), np.uint8)


def frame_mask(x0: int, y0: int, x1: int, y1: int) -> npt.NDArray[np.bool_]:
    """A mask of the frame covering depth pixels [x0, x1) x [y0, y1)."""
    m = np.zeros((MH, MW), bool)
    m[round(y0 * MH / DH) : round(y1 * MH / DH), round(x0 * MW / DW) : round(x1 * MW / DW)] = True
    return m


def test_trim_cuts_a_spill_onto_a_far_wall() -> None:
    mm, flags = scene()
    obj = frame_mask(300, 150, 600, 400)
    spill = frame_mask(600, 200, 760, 300)
    # Most of a spill has no depth, as on the water surface.
    flags[200:300, 600:760:3] = depth.INVALID_LOW_CONFIDENCE
    flags[200:300, 601:760:3] = depth.INVALID_LOW_CONFIDENCE
    got = depth.trim(obj | spill, mm, flags)
    assert (got >= obj).all()
    # Pixels without depth right at the object's edge can't be told from it.
    assert np.flatnonzero(got.any(axis=0))[-1] < obj.any(axis=0).nonzero()[0][-1] + 3


def test_trim_drops_a_detached_part_without_depth() -> None:
    mm, flags = scene()
    obj = frame_mask(300, 150, 600, 400)
    glint = frame_mask(320, 80, 400, 120)
    flags[80:120, 320:400] = depth.INVALID_LOW_CONFIDENCE
    assert (depth.trim(obj | glint, mm, flags) == obj).all()


def test_trim_keeps_the_object_and_far_pixels_it_walls_in() -> None:
    mm, flags = scene()
    mm[260:280, 440:460] = 5000
    obj = frame_mask(300, 150, 600, 400)
    assert (depth.trim(obj, mm, flags) == obj).all()


def test_trim_keeps_a_mask_without_enough_depth() -> None:
    mm, flags = scene()
    mask = frame_mask(300, 150, 760, 400)
    flags[150:400, 300:600] = depth.INVALID_NO_MATCH
    flags[150:400, 600:700] = depth.INVALID_LOW_CONFIDENCE
    assert (depth.trim(mask, mm, flags) == mask).all()


class TrackApi:
    def __init__(self) -> None:
        self.boxes: list[worker_pb2.TrackedBox] = []

    def report_track(self, req: worker_pb2.ReportTrackRequest) -> None:
        self.boxes.extend(req.boxes)


class SpillTracker:
    """SAM that spills from the object onto the wall to its right."""

    model_id = "sam"
    supports_exemplars = False

    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]:
        spill = frame_mask(300, 150, 600, 400) | frame_mask(600, 200, 760, 300)
        for _ in frames:
            yield spill

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]:
        raise AssertionError("not called")

    def features(self, frame: Frame) -> Embedding:
        raise AssertionError("not called")

    def find_similar(self, frame: Frame, box: Box) -> list[Box]:
        raise AssertionError("not called")

    def embed(self, frame: Frame) -> bytes:
        raise AssertionError("not called")

    def load_embedding(self, data: bytes) -> Embedding:
        raise AssertionError("not called")


def test_tracking_trims_masks_on_frames_with_depth(monkeypatch: pytest.MonkeyPatch) -> None:
    mm, flags = scene()
    d, m = depth.encode(mm, flags)
    frame = cv2.imencode(".png", np.zeros((1080, 1920, 3), np.uint8))[1].tobytes()
    files = {"f": frame, "d": d, "m": m, "bad": b"not a png"}
    monkeypatch.setattr(main, "fetch", lambda url: files[url])
    task = worker_pb2.TrackTask(
        id=1,
        frames=[
            worker_pb2.TaskFrame(id=1, url="f", depth_url="d", depth_mask_url="m"),
            worker_pb2.TaskFrame(id=2, url="f"),
            worker_pb2.TaskFrame(id=3, url="f", depth_url="bad", depth_mask_url="m"),
        ],
        box=annotation_pb2.Box(x=0.3, y=0.3, width=0.3, height=0.4),
    )
    api = TrackApi()
    main.run_track(cast(Api, api), SpillTracker(), task)
    right = {b.frame_id: b.box.x + b.box.width for b in api.boxes}
    assert right[1] == pytest.approx(600 / DW, abs=0.002)
    # Without depth, or with depth that can't be read, SAM's mask stands.
    assert right[2] == right[3] == pytest.approx(760 / DW, abs=0.002)
