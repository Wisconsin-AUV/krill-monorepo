import numpy as np
import numpy.typing as npt

from krill_worker import depth_refine
from krill_worker.depth_refine import Refinement

W, H = 240, 120


def blended_step() -> npt.NDArray[np.float32]:
    """A near thing (disparity 20) right of column 120 in front of a far one
    (10), blended over the six columns before it."""
    d = np.full((H, W), 10.0, np.float32)
    d[:, 120:] = 20.0
    d[:, 114:120] = np.linspace(10.0, 20.0, 8, dtype=np.float32)[1:-1]
    return d


def step_guide(column: int = 118) -> npt.NDArray[np.float32]:
    """A guide with its step at column, in its own units."""
    g = np.full((H, W), 1.0, np.float32)
    g[:, column:] = 3.0
    return g


def test_a_blended_step_becomes_hard_where_the_guide_has_it() -> None:
    out, edge = depth_refine.refine(blended_step(), step_guide())
    assert np.abs(out[:, :110] - 10.0).max() < 0.2
    assert np.abs(out[:, 126:] - 20.0).max() < 0.2
    # No in-between depths are left, and the step is the guide's.
    assert not ((out > 11.5) & (out < 18.5)).any()
    step = np.argmax(out > 15, axis=1)
    assert np.abs(step - 118).max() <= 1
    # The outline is the far pixel beside it, never the near thing.
    assert edge.any()
    assert (out[edge] < 15).all()
    ys, xs = np.nonzero(edge)
    assert (np.abs(xs - (step[ys] - 1)) <= 1).all()


def test_no_outline_when_asked() -> None:
    out, edge = depth_refine.refine(blended_step(), step_guide(), Refinement(outline=False))
    assert not ((out > 11.5) & (out < 18.5)).any()
    assert not edge.any()


def test_the_far_side_of_a_step_takes_the_background() -> None:
    # The matcher reads the background beside a near thing too far: 7 for
    # twelve columns where the rest of it is 10.
    d = np.full((H, W), 10.0, np.float32)
    d[:, 120:] = 20.0
    d[:, 108:120] = 7.0
    out, _ = depth_refine.refine(d, step_guide(120))
    assert np.abs(out[:, 100:118] - 10.0).max() < 0.5
    assert np.abs(out[:, 124:] - 20.0).max() < 0.2


def test_a_patch_takes_what_surrounds_it() -> None:
    d = np.full((H, W), 10.0, np.float32)
    d[50:58, 60:70] = 13.0
    out, edge = depth_refine.refine(d, np.ones((H, W), np.float32))
    assert np.abs(out - 10.0).max() < 0.2
    assert not edge.any()


def test_a_slope_is_left_alone() -> None:
    # A floor running away from the camera at the working size, and a guide
    # that agrees.
    d = np.repeat(np.linspace(4.0, 12.0, 540, dtype=np.float32)[:, None], 960, axis=1)
    out, edge = depth_refine.refine(d, d.copy())
    # The smoother flattens the rows at the frame's edge a little.
    assert np.abs(out - d)[40:-40].max() < 0.02
    assert np.abs(out - d).max() < 0.2
    assert not edge.any()
