import cv2
import numpy as np
import numpy.typing as npt
import pytest

from krill_worker import depth, neural_depth
from krill_worker.depth_refine import WORK_WIDTH

W, H = 1280, 720
F, B = 700.0, 0.05
# The wall and the box in front of it, in frame pixels of disparity.
FAR, NEAR = 16.0, 48.0
BOX = (slice(200, 500), slice(500, 800))


class FakeMatcher:
    """Gives the disparity of a box in front of a wall, exactly."""

    def __call__(
        self, left: npt.NDArray[np.uint8], right: npt.NDArray[np.uint8]
    ) -> tuple[npt.NDArray[np.float32], npt.NDArray[np.float32]]:
        h, w = left.shape[:2]
        full = np.full((h, w), FAR, np.float32)
        full[BOX] = NEAR
        size = neural_depth.work_size(w, h)
        d = cv2.resize(full, size, interpolation=cv2.INTER_NEAREST) * np.float32(size[0] / w)
        return np.asarray(d, np.float32), np.asarray(d, np.float32)


def frame() -> npt.NDArray[np.uint8]:
    return np.full((H, W, 3), 128, np.uint8)


def test_work_size_keeps_the_shape() -> None:
    assert neural_depth.work_size(1920, 1080) == (WORK_WIDTH, 540)
    assert neural_depth.work_size(1280, 720) == (WORK_WIDTH, 540)


@pytest.mark.parametrize("scale", [0.5, 0.75])
def test_compute_gives_depth_in_mm_at_the_settings_scale(scale: float) -> None:
    s = depth.Settings(scale=scale)
    mm, flags = neural_depth.compute(frame(), frame(), F, B, s, FakeMatcher())
    dw, dh = depth.size(W, H, scale)
    assert mm.shape == flags.shape == (dh, dw)
    box = (
        slice(int(220 * scale), int(480 * scale)),
        slice(int(520 * scale), int(780 * scale)),
    )
    near = F * B * 1000 / NEAR
    far = F * B * 1000 / FAR
    assert (flags[box] == 0).all()
    assert np.abs(mm[box].astype(np.float64) - near).max() < 0.02 * near
    wall = mm[int(600 * scale) :, int(100 * scale) :]
    assert np.abs(wall.astype(np.float64) - far).max() < 0.02 * far
    assert (mm[flags != 0] == 0).all()


def test_compute_outlines_the_far_side_of_the_step() -> None:
    _, flags = neural_depth.compute(frame(), frame(), F, B, depth.Settings(), FakeMatcher())
    edge = (flags & depth.INVALID_EDGE) != 0
    assert edge.any()
    # Only around the box, and never on it.
    ys, xs = np.nonzero(edge)
    assert ys.min() >= 95 and ys.max() <= 255 and xs.min() >= 245 and xs.max() <= 405
    assert not edge[110:240, 260:390].any()
    assert edge.mean() < 0.01


def test_compute_flags_what_the_right_eye_cannot_see() -> None:
    s = depth.Settings()
    _, flags = neural_depth.compute(frame(), frame(), F, B, s, FakeMatcher())
    strip = (flags & depth.INVALID_STRIP) != 0
    # The wall's match leaves the right eye FAR pixels in: 8 at half scale.
    assert strip[:, :7].all()
    assert not strip[:, 9:].any()


def test_compute_flags_the_housing() -> None:
    housing = np.zeros((H, W), np.uint8)
    housing[600:, :] = 255
    _, flags = neural_depth.compute(
        frame(), frame(), F, B, depth.Settings(), FakeMatcher(), housing_left=housing
    )
    assert ((flags[310:] & depth.INVALID_HOUSING) != 0).all()
    assert not (flags[:290] & depth.INVALID_HOUSING).any()


def test_neural_matcher_on_a_shifted_pair() -> None:
    pytest.importorskip("torch")
    pytest.importorskip("timm")
    pytest.importorskip("transformers")
    try:
        matcher = neural_depth.NeuralMatcher()
    except OSError as e:
        pytest.skip(f"the weights aren't here and can't be fetched: {e}")
    rng = np.random.default_rng(0)
    shift = 32
    noise = rng.integers(0, 256, (H // 8, (W + shift) // 8, 3), dtype=np.uint8)
    wide = cv2.resize(noise, (W + shift, H), interpolation=cv2.INTER_CUBIC)
    left = np.ascontiguousarray(wide[:, :W], np.uint8)
    right = np.ascontiguousarray(wide[:, shift:], np.uint8)
    disparity, guide = matcher(left, right)
    size = neural_depth.work_size(W, H)
    assert disparity.shape == guide.shape == (size[1], size[0])
    want = shift * size[0] / W
    inner = disparity[40:-40, 80:-40]
    assert abs(float(np.median(inner)) - want) < 0.1 * want
    mm, flags = neural_depth.compute(left, right, F, B, depth.Settings(), matcher)
    assert (flags == 0).mean() > 0.8
    depth_mm = F * B * 1000 / shift
    assert abs(float(np.median(mm[flags == 0])) - depth_mm) < 0.1 * depth_mm


def test_the_matcher_follows_the_environment(monkeypatch: pytest.MonkeyPatch) -> None:
    from krill_worker import main

    monkeypatch.delenv("KRILL_DEPTH_MATCHER", raising=False)
    assert main.depth_matcher() is None
    monkeypatch.setenv("KRILL_DEPTH_MATCHER", "sgbm")
    assert main.depth_matcher() is None
    monkeypatch.setenv("KRILL_DEPTH_MATCHER", "fast")
    with pytest.raises(ValueError, match="sgbm or neural"):
        main.depth_matcher()
