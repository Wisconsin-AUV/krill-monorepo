import random
from copy import deepcopy
from pathlib import Path
from types import SimpleNamespace
from typing import Any

import cv2
import numpy as np
import pytest
from krill.v1 import export_pb2

from krill_worker import augment, water

EVERYTHING = export_pb2.Augmentation(aspect=1.5, underwater=1, shadows=1, noise=1)


def test_vary_leaves_the_cached_image_alone() -> None:
    im = np.random.default_rng(0).integers(0, 256, (90, 160, 3), dtype=np.uint8)
    before = im.copy()
    for seed in range(20):
        augment.vary(im, EVERYTHING, np.random.default_rng(seed))
    assert np.array_equal(im, before)


def test_stretch_only_shrinks_one_side_within_the_ratio() -> None:
    im = np.zeros((360, 640, 3), np.uint8)
    for seed in range(50):
        h, w = augment.stretch(im, np.random.default_rng(seed), 1.5).shape[:2]
        assert (h == 360) != (w == 640)
        assert h <= 360 and w <= 640
        assert 640 / 360 / 1.5 - 0.01 <= w / h <= 640 / 360 * 1.5 + 0.01


def test_overlapping_shadows_stay_within_the_patch_gain() -> None:
    gray = np.full((60, 80, 3), 200, np.uint8)
    lo, hi = 200 * (1 - augment.MAX_PATCH_GAIN), 200 * (1 + augment.MAX_PATCH_GAIN)
    for seed in range(200):
        out = augment.shadows(gray, np.random.default_rng(seed)).astype(int)
        assert out.min() >= int(lo) and out.max() <= min(255, round(hi))


def test_no_water_leaves_the_image_unchanged() -> None:
    im = np.random.default_rng(0).integers(0, 256, (90, 160, 3), dtype=np.uint8)
    assert np.array_equal(augment.through_water(im, 0.0), im)


def test_deep_water_is_the_veiling_light() -> None:
    im = np.random.default_rng(0).integers(0, 256, (90, 160, 3), dtype=np.uint8)
    b = water.VEILING_LIGHT
    encoded = np.where(b <= 0.0031308, b * 12.92, 1.055 * b ** (1 / 2.4) - 0.055) * 255
    assert (np.abs(augment.through_water(im, 1000.0) - encoded) <= 0.5).all()


# augment_test.go checks the API's copy against the same pixels.
WATER_PIXELS = [[0, 0, 0], [255, 255, 255], [200, 150, 100], [40, 90, 160]]
THROUGH_WATER = {
    1.0: [[27, 17, 0], [253, 245, 187], [199, 145, 71], [50, 88, 116]],
    2.5: [[46, 31, 0], [250, 230, 116], [198, 137, 41], [61, 86, 70]],
    5.0: [[65, 43, 0], [245, 208, 49], [196, 126, 12], [75, 83, 26]],
}


def test_water_matches_the_api() -> None:
    im = np.array([WATER_PIXELS], np.uint8)
    for d, want in THROUGH_WATER.items():
        assert augment.through_water(im, d)[0].tolist() == want


def test_underwater_takes_red_away_not_blue() -> None:
    gray = np.full((8, 8, 3), 128, np.uint8)
    for seed in range(20):
        b, _, r = augment.underwater(gray, np.random.default_rng(seed)).mean(axis=(0, 1))
        assert b > r


def test_unset_water_is_our_pools() -> None:
    w = augment.water_of(export_pb2.Augmentation())
    assert w.distance == water.DISTANCE
    for got, pool in zip(w[:3], augment.POOL_WATER[:3], strict=True):
        assert got.tolist() == pool.tolist()

    some = augment.water_of(
        export_pb2.Augmentation(
            water_veiling_light_b=0, water_attenuation_r=0.3, water_distance_max=8
        )
    )
    assert some.veiling_light.tolist() == [0, *water.VEILING_LIGHT[1:]]
    assert some.attenuation.tolist() == [*water.ATTENUATION[:2], 0.3]
    assert some.backscatter.tolist() == water.BACKSCATTER.tolist()
    assert some.distance == (water.DISTANCE[0], 8)
    assert w.farther == water.FARTHER == some.farther
    assert augment.water_of(export_pb2.Augmentation(water_farther_max=0)).farther == 0
    assert w.by_depth == water.BY_DEPTH == some.by_depth
    assert augment.water_of(export_pb2.Augmentation(water_by_depth=0)).by_depth == 0


# A ZED camera's corrected full HD frames, fx 1329.25 px, with a 0.305 m
# class, one of unknown size, and a 0.61 m class. sight_test.go checks the
# API's distances and depths against the same numbers.
ZED = augment.Sight([0.305, 0.0, 0.61], 1329.25 / 1920)
SIGN = [0.4, 0.3, 0.5, 0.45]
UNKNOWN = [0.0, 0.0, 1.0, 1.0]
BOARD = [0.7, 0.2, 0.75, 0.5]
CLOSE_BOARD = [0.7, 0.2, 0.75, 0.7]
NEAREST = [
    (ZED, [SIGN], [0], 2.1115690104166664),
    (ZED, [BOARD], [2], 2.5026003086419752),
    (ZED, [BOARD, UNKNOWN, SIGN], [2, 1, 0], 2.1115690104166664),
    (ZED, [SIGN, CLOSE_BOARD], [0, 2], 1.5015601851851852),
    (ZED, [UNKNOWN], [1], 0.0),
    (ZED, [], [], 0.0),
    (augment.Sight(ZED.sizes, 0.0), [SIGN], [0], 0.0),
]
SIZED_DEPTH = [(2, 1.5, 0.8, 1.75), (2, 1, 1, 0), (3, 1, 0.5, 3), (4, 3, 0.5, 5), (2, 1, 1.4, 0)]


def test_nearest_matches_the_api() -> None:
    for sight, boxes, classes, want in NEAREST:
        got = augment.nearest(np.array(boxes, np.float64), classes, sight, 1920, 1080)
        assert got == pytest.approx(want, abs=1e-9)


def test_sized_depth_matches_the_api() -> None:
    for z, k, s, want in SIZED_DEPTH:
        assert augment.sized_depth(z, k, s) == pytest.approx(want, abs=1e-12)
    w = augment.POOL_WATER._replace(distance=(0.5, 2.0))
    assert augment.sized_depth(2, 1, 1.4, w) == 0.5


def test_depth_falls_back_to_the_range() -> None:
    rng = np.random.default_rng(0)
    assert all(0 <= augment.depth(rng, augment.POOL_WATER) <= 5 for _ in range(100))
    off = augment.POOL_WATER._replace(farther=0.0)
    drawn = [augment.depth(rng, off, 0.5) for _ in range(100)]
    # Sized, d would be at most 1 m for an object 0.5 m away.
    assert all(0 <= d <= 5 for d in drawn) and max(drawn) > 1


def test_sized_water_grows_with_distance() -> None:
    gray = np.full((8, 8, 3), 128, np.uint8)
    aug = export_pb2.Augmentation(underwater=1)

    def red(near: float) -> int:
        return int(augment.vary(gray, aug, np.random.default_rng(3), near)[0, 0, 2])

    assert red(4.0) < red(0.8) < 128


def test_sights_of_the_manifest() -> None:
    sights = augment.Sights.of({"class_sizes": [0.305, 0], "focal_lengths": {"28": 0.69}})
    assert sights.of_image("/data/images/train/v28_f008870.jpg") == augment.Sight([0.305, 0], 0.69)
    assert sights.of_image("/data/images/train/v28_f008870_a1.jpg").focal == 0.69
    assert sights.of_image("/data/images/train/v7_f000001.jpg").focal == 0
    assert augment.Sights.of({}).of_image("v28_f000001.jpg") == augment.Sight([], 0)


def test_zoom_is_drawn_before_ultralytics_warps() -> None:
    ultralytics = pytest.importorskip("ultralytics.data.augment")
    warp = ultralytics.RandomPerspective(scale=0.5)
    mixup = SimpleNamespace(pre_transform=ultralytics.Compose([warp]))
    pipeline = ultralytics.Compose([ultralytics.Compose([warp]), mixup])
    assert augment.perspectives(pipeline) == [warp]

    zoom = augment.Zoom()
    zoom.hook(pipeline)
    zoom.hook(pipeline)
    assert zoom.scale == 0.5
    img = np.zeros((64, 64, 3), np.uint8)
    for _ in range(5):
        s = zoom.next()
        # Mosaic's other images see the same zoom.
        assert zoom.next() == s and 0.5 <= s <= 1.5
        assert warp.get_params({"img": img})["scale"] == s
        assert warp.scale == 0.5 and zoom.pending is None


def test_wrapper_waters_the_nearest_object_by_its_distance() -> None:
    gray = np.full((108, 192, 3), 128, np.uint8)
    sights = augment.Sights([0.305], {28: 1329.25 / 1920})

    def get(h: float) -> dict[str, object]:
        return {
            "img": gray,
            "im_file": "images/train/v28_f000001.jpg",
            "cls": np.zeros((1, 1), np.float32),
            "instances": Instances(np.array([[0.5, 0.5, h * 1080 / 1920, h]], np.float32)),
            "ori_shape": (1080, 1920),
            "resized_shape": (108, 192),
        }

    def red(h: float) -> int:
        dataset = SimpleNamespace(get_image_and_label=get)
        load = augment.varied(dataset, export_pb2.Augmentation(underwater=1), (), sights)
        random.seed(3)
        return int(load(h)["img"][0, 0, 2])

    # About 0.8 m and 4 m away.
    assert red(0.094) < red(0.47) < 128


def test_vary_sees_through_the_augmentations_water() -> None:
    murky = export_pb2.Augmentation(
        underwater=1,
        water_attenuation_b=5,
        water_attenuation_g=5,
        water_attenuation_r=5,
        water_backscatter_b=5,
        water_backscatter_g=5,
        water_backscatter_r=5,
        water_veiling_light_b=0.1,
        water_veiling_light_g=0.5,
        water_veiling_light_r=0.2,
        water_distance_min=20,
        water_distance_max=30,
    )
    gray = np.full((8, 8, 3), 128, np.uint8)
    b = np.array([0.1, 0.5, 0.2])
    encoded = (1.055 * b ** (1 / 2.4) - 0.055) * 255
    out = augment.vary(gray, murky, np.random.default_rng(0))
    assert (np.abs(out - encoded) <= 0.5).all()

    # Red has no veiling light, so without attenuation it passes unchanged.
    clear = augment.vary(
        gray, export_pb2.Augmentation(underwater=1, water_attenuation_r=0), np.random.default_rng(0)
    )
    assert (clear[..., 2] == 128).all()


# Depth codes and a frame, BGR, with the pixels haze_test.go checks the API's
# water by depth against. With k/s = 2 each pixel gets its own distance in
# water, within 5 m: 0.25, 1, and 2 m across the top half, 4 m and then 5 m
# across the bottom.
GOLDEN_CODES = np.array([[1, 65, 97], [129, 161, 255]], np.uint8)
GOLDEN_FRAME = np.array(
    [[(40 + 30 * x, 200 - 20 * y, 60 + 40 * x + 10 * y) for x in range(5)] for y in range(4)],
    np.uint8,
)
WATER_BY_DEPTH = [
    [[43, 198, 55], [71, 198, 92], [103, 192, 101], [131, 192, 131], [160, 185, 117]],
    [[43, 178, 64], [71, 178, 101], [103, 173, 109], [131, 173, 138], [160, 167, 122]],
    [[70, 138, 15], [88, 138, 28], [112, 134, 26], [136, 134, 36], [161, 134, 45]],
    [[70, 122, 18], [88, 122, 31], [112, 119, 29], [136, 119, 38], [161, 119, 47]],
]


def test_depth_codes_match_the_api() -> None:
    q = np.array([1, 65, 97, 129, 161, 255])
    assert augment.depth_meters(q).tolist() == [0.25, 1, 2, 4, 8, 61.28660996470872]


def test_water_by_depth_matches_the_api() -> None:
    out = augment.through_water_by_depth(GOLDEN_FRAME, GOLDEN_CODES, 2.5, 1.25)
    assert out.tolist() == WATER_BY_DEPTH


def test_water_by_depth_at_one_distance_is_sized_water() -> None:
    for z in (0.5, 1, 2.5, 4):
        q = np.uint8(round(32 * np.log2(z)) + 65)
        codes = np.full((3, 4), q, np.uint8)
        d = augment.sized_depth(float(augment.depth_meters(np.array(q))), 2.2, 0.9)
        want = augment.through_water(GOLDEN_FRAME, d)
        assert (augment.through_water_by_depth(GOLDEN_FRAME, codes, 2.2, 0.9) == want).all()


def test_water_by_depth_with_nothing_farther_leaves_the_frame() -> None:
    out = augment.through_water_by_depth(GOLDEN_FRAME, GOLDEN_CODES, 1.3, 1.3)
    assert (out == GOLDEN_FRAME).all()


def test_water_by_depth_follows_a_stretch() -> None:
    near, far = round(32 * np.log2(0.5)) + 65, round(32 * np.log2(4)) + 65
    codes = np.array([[near, far]], np.uint8)
    for w in (2, 7, 640):
        out = augment.through_water_by_depth(np.full((3, w, 3), 128, np.uint8), codes, 2, 1)
        farther = np.arange(w) >= (w + 1) // 2
        assert ((out[1, :, 2] < 100) == farther).all()


def test_vary_waters_by_depth() -> None:
    gray = np.full((8, 8, 3), 128, np.uint8)
    codes = np.array([[65, 161]], np.uint8)
    aug = export_pb2.Augmentation(underwater=1)
    out = augment.vary(gray, aug, np.random.default_rng(0), depth=codes)
    rng = np.random.default_rng(0)
    rng.random(), rng.random()
    want = augment.through_water_by_depth(gray, codes, rng.uniform(1.0, water.FARTHER), 1.0)
    assert (out == want).all()
    assert out[0, 0, 2] > out[0, 7, 2]

    aug.water_by_depth = 0
    out = augment.vary(gray, aug, np.random.default_rng(0), depth=codes)
    assert (out == out[0, 0]).all()


def test_wrapper_reads_depth_beside_the_image(tmp_path: Path) -> None:
    (tmp_path / "images" / "train").mkdir(parents=True)
    (tmp_path / "depth" / "train").mkdir(parents=True)
    near, far = np.full((3, 4), 65, np.uint8), np.full((3, 4), 161, np.uint8)
    far[:, :2] = 65
    cv2.imwrite(str(tmp_path / "depth" / "train" / "v1_f000001.png"), far)
    cv2.imwrite(str(tmp_path / "depth" / "train" / "v1_f000002.png"), near)
    gray = np.full((30, 40, 3), 128, np.uint8)

    def load(name: str, depth: bool) -> augment.Image:
        def get(_: int) -> dict[str, object]:
            return {
                "img": gray,
                "im_file": str(tmp_path / "images" / "train" / f"{name}.jpg"),
                "cls": np.zeros((0, 1), np.float32),
                "instances": Instances(np.zeros((0, 4), np.float32)),
                "ori_shape": (30, 40),
                "resized_shape": (30, 40),
            }

        dataset = SimpleNamespace(get_image_and_label=get)
        aug = export_pb2.Augmentation(underwater=1)
        random.seed(3)
        return np.asarray(augment.varied(dataset, aug, depth=depth)(0)["img"])

    by_depth = load("v1_f000001", True)
    assert by_depth[:, 30, 2].max() < by_depth[:, 0, 2].min()
    assert (load("v1_f000001", False) == load("v1_f000001", False)[0, 0]).all()
    # An image the export wrote no depth for gets one d for all of it.
    assert (load("v1_f000003", True) == load("v1_f000003", True)[0, 0]).all()
    assert augment.read_depth(str(tmp_path / "images" / "train" / "v1_f000002.jpg")) is not None


RED, GREEN = (0, 0, 255), (0, 255, 0)
BLACK = np.zeros((120, 200, 3), np.uint8)
DISTRACTOR = np.full((50, 70, 3), GREEN, np.uint8)


def red(im: np.ndarray, polygons: list[np.ndarray]) -> np.ndarray:
    im = im.copy()
    cv2.fillPoly(im, [np.round(p).astype(np.int32) for p in polygons], RED)
    return im


def mask(shape: tuple[int, ...], polygon: np.ndarray) -> np.ndarray:
    m = np.zeros(shape[:2], np.uint8)
    cv2.fillPoly(m, [np.round(polygon).astype(np.int32)], 1)
    return m


def interior(shape: tuple[int, ...], polygon: np.ndarray) -> np.ndarray:
    """The polygon's pixels away from its edge, which resampling blurs."""
    m = cv2.erode(
        mask(shape, polygon),
        np.ones((5, 5), np.uint8),
        borderType=cv2.BORDER_CONSTANT,
        borderValue=0,
    )
    return np.asarray(m > 0)


def test_pasted_labels_land_on_the_pasted_pixels() -> None:
    diamond = np.array([[60, 10], [100, 50], [60, 90], [20, 50]], np.float32)
    square = np.array([[130, 30], [180, 30], [180, 80], [130, 80]], np.float32)
    im = red(BLACK, [diamond, square])
    before, distractor, unmoved = im.copy(), DISTRACTOR.copy(), square.copy()
    for polygon in (diamond, square):
        for seed in range(20):
            out, pasted, kept = augment.paste(
                im, [polygon], distractor, np.random.default_rng(seed)
            )
            assert kept == [0]
            p = pasted[0]
            # Ultralytics resizes and rotates the whole image afterwards, so
            # paste only moves objects.
            shift = p - polygon
            assert np.allclose(shift, shift[0])
            assert (p >= 0).all() and (p[:, 0] <= 200).all() and (p[:, 1] <= 120).all()
            inside = interior(out.shape, p)
            assert inside.sum() > 0
            assert (np.abs(out[inside].astype(int) - RED) <= 2).all()
            k = 2 * augment.FEATHER + 3
            outside = cv2.dilate(mask(out.shape, p), np.ones((k, k), np.uint8)) == 0
            assert (out[outside] == GREEN).all()
    assert np.array_equal(im, before) and np.array_equal(distractor, DISTRACTOR)
    assert np.array_equal(square, unmoved)


def test_paste_drops_what_cannot_be_placed_without_overlap() -> None:
    boxes = [
        np.array([[x, y], [x + 55, y], [x + 55, y + 55], [x, y + 55]], np.float32)
        for x in (0, 70, 140)
        for y in (0, 60)
    ]
    im = red(BLACK, boxes)
    dropped = 0
    for seed in range(20):
        _, pasted, kept = augment.paste(im, boxes, DISTRACTOR, np.random.default_rng(seed))
        dropped += len(boxes) - len(kept)
        masks = [mask(im.shape, p) for p in pasted]
        for i, a in enumerate(masks):
            for b in masks[i + 1 :]:
                overlap = (a & b).sum()
                assert overlap <= augment.MAX_PASTE_OVERLAP * min(a.sum(), b.sum())
    assert dropped > 0


def test_paste_without_labels_is_the_distractor() -> None:
    out, pasted, kept = augment.paste(BLACK, [], DISTRACTOR, np.random.default_rng(0))
    assert out.shape == BLACK.shape and (out == GREEN).all()
    assert pasted == [] and kept == []


class Instances:
    """The parts of Ultralytics' Instances that the wrapper relies on."""

    def __init__(
        self,
        bboxes: np.ndarray,
        segments: np.ndarray | None = None,
        keypoints: np.ndarray | None = None,
        bbox_format: str = "xywh",
        normalized: bool = True,
    ) -> None:
        self._bboxes = SimpleNamespace(format=bbox_format)
        self.bboxes = bboxes
        self.segments = segments if segments is not None else np.zeros((0, 0, 2), np.float32)
        self.keypoints = keypoints
        self.normalized = normalized

    def convert_bbox(self, format: str) -> None:
        b = self.bboxes
        if (self._bboxes.format, format) == ("xywh", "xyxy"):
            self.bboxes = np.concatenate([b[:, :2] - b[:, 2:] / 2, b[:, :2] + b[:, 2:] / 2], 1)
        elif (self._bboxes.format, format) == ("xyxy", "xywh"):
            self.bboxes = np.concatenate([(b[:, :2] + b[:, 2:]) / 2, b[:, 2:] - b[:, :2]], 1)
        self._bboxes.format = format

    def denormalize(self, w: int, h: int) -> None:
        if self.normalized:
            self.bboxes = self.bboxes * (w, h, w, h)
            self.segments = self.segments * (w, h)
            if self.keypoints is not None:
                self.keypoints = self.keypoints * (w, h, 1)
            self.normalized = False

    def normalize(self, w: int, h: int) -> None:
        if not self.normalized:
            self.bboxes = self.bboxes / (w, h, w, h)
            self.segments = self.segments / (w, h)
            if self.keypoints is not None:
                self.keypoints = self.keypoints / (w, h, 1)
            self.normalized = True


def test_wrapper_relabels_detect_and_obb_objects_where_they_were_pasted(
    tmp_path: Path,
) -> None:
    # Normalized to the 400x240 original; loaded at 200x120 like Ultralytics.
    im = red(BLACK, [np.array([[40, 30], [80, 30], [80, 90], [40, 90]], np.float32)])
    labels = {
        "detect": Instances(np.array([[0.3, 0.5, 0.2, 0.5]], np.float32)),
        "obb": Instances(
            np.array([[0.3, 0.5, 0.2, 0.5]], np.float32),
            # Ultralytics resamples OBB corners along the outline.
            np.array([[[0.2, 0.25], [0.4, 0.25], [0.4, 0.75], [0.2, 0.75], [0.2, 0.5]]]),
        ),
        "empty": Instances(np.zeros((0, 4), np.float32)),
    }

    def get(task: str) -> dict[str, object]:
        n = len(labels[task].bboxes)
        return {
            "img": im,
            "cls": np.ones((n, 1), np.float32),
            "instances": deepcopy(labels[task]),
            "ori_shape": (240, 400),
            "resized_shape": (120, 200),
        }

    distractor = tmp_path / "d.png"
    cv2.imwrite(str(distractor), DISTRACTOR)
    dataset = SimpleNamespace(get_image_and_label=get)
    load = augment.varied(dataset, export_pb2.Augmentation(distractors=1, degrees=45), [distractor])

    for task in ("detect", "obb"):
        label = load(task)
        out, instances = label["img"], label["instances"]
        assert instances._bboxes.format == "xywh" and instances.normalized
        assert label["cls"].shape == (1, 1)
        x, y, w, h = instances.bboxes[0] * (200, 120, 200, 120)
        assert (out[round(y), round(x)] == RED).all()
        m = augment.FEATHER + 2
        box = np.zeros(out.shape[:2], bool)
        box[
            max(0, round(y - h / 2) - m) : round(y + h / 2) + m,
            max(0, round(x - w / 2) - m) : round(x + w / 2) + m,
        ] = True
        assert (out[~box] == GREEN).all()
        if task == "obb":
            corners = instances.segments[0] * (200, 120)
            inside = interior(out.shape, corners)
            assert (np.abs(out[inside].astype(int) - RED) <= 2).all()

    label = load("empty")
    assert (label["img"] == GREEN).all() and len(label["cls"]) == 0


def test_pasted_pose_objects_carry_their_keypoints() -> None:
    im = red(BLACK, [np.array([[40, 30], [80, 30], [80, 90], [40, 90]], np.float32)])
    # On the object, unlabeled, and hidden off to its right, which leaves the
    # image when the object moves right.
    keypoints = np.array([[[50, 40, 2], [0, 0, 0], [195, 60, 1]]]) / (200, 120, 1)
    left = 0
    for seed in range(30):
        label: dict[str, Any] = {
            "img": im,
            "cls": np.ones((1, 1), np.float32),
            "instances": Instances(np.array([[0.3, 0.5, 0.2, 0.5]]), None, keypoints.copy()),
        }
        augment.pasted(label, DISTRACTOR, np.random.default_rng(seed))
        out, instances = label["img"], label["instances"]
        assert instances.normalized and len(label["cls"]) == 1
        dx, dy = instances.bboxes[0, :2] * (200, 120) - (60, 60)
        on, unlabeled, off = instances.keypoints[0] * (200, 120, 1)
        assert on == pytest.approx((50 + dx, 40 + dy, 2), abs=1e-3)
        assert (out[round(on[1]), round(on[0])] == RED).all()
        assert (unlabeled == 0).all()
        if 195 + dx > 200:
            assert (off == 0).all()
            left += 1
        else:
            assert off == pytest.approx((195 + dx, 60 + dy, 1), abs=1e-3)
    assert 0 < left < 30
