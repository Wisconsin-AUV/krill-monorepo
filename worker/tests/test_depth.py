from typing import cast

import cv2
import numpy as np
import numpy.typing as npt
import pytest
from krill.v1 import worker_pb2

from krill_worker import depth, main
from krill_worker.api import Api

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
