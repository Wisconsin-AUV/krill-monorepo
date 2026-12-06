"""Krill's own training augmentations, applied to each image as it is loaded,
before Ultralytics' mosaic and affine steps.

Every step returns a new array: Ultralytics hands back the same cached image
each time an index is loaded again.
"""

import logging
import random
import re
from collections import OrderedDict
from collections.abc import Callable, Sequence
from pathlib import Path
from typing import Any, NamedTuple

import cv2
import numpy as np
import numpy.typing as npt
from krill.v1 import export_pb2

from krill_worker import water

log = logging.getLogger(__name__)

Image = npt.NDArray[np.uint8]
# An object's outline as (x, y) pixel corners in the loaded image.
Outline = npt.NDArray[np.float32]

# Light and shadow patches scale brightness by at most this much either way.
MAX_PATCH_GAIN = 0.45
MAX_PATCHES = 3

NOISE_SIGMA = (2.0, 10.0)

# Pixels around each pasted object over which its surroundings fade into the
# distractor, so its edge isn't a hard cut.
FEATHER = 4
# A spot is rejected when it covers more than this share of the smaller of the
# new object and an object already pasted there.
MAX_PASTE_OVERLAP = 0.1
PASTE_TRIES = 20

# Decoded distractors kept by each dataloader process, shrunk to this long
# side first.
DISTRACTOR_CACHE_BYTES = 128 << 20
DISTRACTOR_MAX_SIDE = 1280


def stretch(im: Image, rng: np.random.Generator, max_ratio: float) -> Image:
    """Squeeze one side by up to max_ratio. Labels are normalized, so they
    still fit, and shrinking keeps the long side within the training size."""
    ratio = rng.uniform(1.0, max_ratio)
    h, w = im.shape[:2]
    if rng.random() < 0.5:
        w = max(1, round(w / ratio))
    else:
        h = max(1, round(h / ratio))
    return np.asarray(cv2.resize(im, (w, h), interpolation=cv2.INTER_AREA), dtype=np.uint8)


def to_image(a: npt.NDArray[Any]) -> Image:
    return np.asarray(np.clip(a, 0, 255), dtype=np.uint8)


class Water(NamedTuple):
    """The water model's constants, in B, G, R order, the range d is drawn
    from, the most an object of known size is shown farther away, 0 for d
    drawn over the range alone, and the probability that an image with depth
    gets its water by each pixel's own distance."""

    attenuation: npt.NDArray[np.float64]
    backscatter: npt.NDArray[np.float64]
    veiling_light: npt.NDArray[np.float64]
    distance: tuple[float, float]
    farther: float
    by_depth: float


POOL_WATER = Water(
    water.ATTENUATION,
    water.BACKSCATTER,
    water.VEILING_LIGHT,
    water.DISTANCE,
    water.FARTHER,
    water.BY_DEPTH,
)


def water_of(aug: export_pb2.Augmentation) -> Water:
    """aug's water, taking our pool's constant for each field it leaves
    unset."""

    def field(name: str, pool: float) -> float:
        return float(getattr(aug, name)) if aug.HasField(name) else float(pool)

    def channels(name: str, pool: npt.NDArray[np.float64]) -> npt.NDArray[np.float64]:
        return np.array([field(f"water_{name}_{c}", p) for c, p in zip("bgr", pool, strict=True)])

    return Water(
        channels("attenuation", water.ATTENUATION),
        channels("backscatter", water.BACKSCATTER),
        channels("veiling_light", water.VEILING_LIGHT),
        (
            field("water_distance_min", water.DISTANCE[0]),
            field("water_distance_max", water.DISTANCE[1]),
        ),
        field("water_farther_max", water.FARTHER),
        field("water_by_depth", water.BY_DEPTH),
    )


def water_tables(d: npt.NDArray[np.float64], w: Water) -> Image:
    """For each of the depths d, the table of what each B, G, R value becomes
    through d more meters of water, shaped (len(d), 256, 3)."""
    v = np.arange(256) / 255
    light = np.where(v <= 0.04045, v / 12.92, ((v + 0.055) / 1.055) ** 2.4)[None, :, None]
    d = np.asarray(d, np.float64)[:, None]
    kept = np.exp(-w.attenuation * d)[:, None, :]
    haze = (w.veiling_light * (1 - np.exp(-w.backscatter * d)))[:, None, :]
    out = light * kept + haze
    encoded = np.where(out <= 0.0031308, out * 12.92, 1.055 * out ** (1 / 2.4) - 0.055)
    return to_image(np.floor(encoded * 255 + 0.5))


def through_water(im: Image, d: float, w: Water = POOL_WATER) -> Image:
    """im as if seen through d more meters of water, by water.py's model.
    The model is in light, so it applies between decoding sRGB and encoding
    it again; Krill's frames are already underwater, so d only adds to what
    they show. The API's augment.go builds the same table."""
    table = water_tables(np.array([d]), w)[0]
    return np.asarray(cv2.LUT(im, table.reshape(1, 256, 3)), dtype=np.uint8)


# The export writes a train image's depth at depth/{split}/{name}.png beside
# images/{split}/{name}.jpg, one byte per pixel: code q from 1 to 255 is
# 2^((q - DEPTH_CODE_ONE) / DEPTH_CODE_OCTAVE) meters, 0.25 to 61 m, with the
# depth stereo couldn't match filled in from around it. It covers the whole
# image at any size: pixel (x, y) of a w by h image reads code
# (x·width // w, y·height // h). The API's haze.go writes it.
DEPTH_CODE_ONE = 65
DEPTH_CODE_OCTAVE = 32


def depth_meters(q: npt.NDArray[Any]) -> npt.NDArray[np.float64]:
    return np.asarray(np.exp2((np.asarray(q, np.float64) - DEPTH_CODE_ONE) / DEPTH_CODE_OCTAVE))


def depth_path(im_file: str) -> Path:
    p = Path(im_file)
    return p.parent.parent.parent / "depth" / p.parent.name / f"{p.stem}.png"


def read_depth(im_file: str) -> Image | None:
    """The depth codes the export wrote beside an image, or None."""
    path = depth_path(im_file)
    if not path.exists():
        return None
    codes = cv2.imread(str(path), cv2.IMREAD_UNCHANGED)
    if codes is None or codes.ndim != 2 or codes.dtype != np.uint8:
        log.warning("skipping unreadable depth %s", path.name)
        return None
    return np.asarray(codes, np.uint8)


def through_water_by_depth(
    im: Image, codes: Image, k: float, s: float, w: Water = POOL_WATER
) -> Image:
    """im with each pixel shown as if its scene point were k/s times as far,
    s being the zoom of the warp after the water: d = k·z/s - z for its own
    distance z, kept within the d range. This is sized_depth for every pixel
    instead of the nearest object alone, so the water grows with each pixel's
    distance rather than being the same in front of near and far. The API's
    haze.go matches it."""
    h, width = im.shape[:2]
    ch, cw = codes.shape
    q = codes[(np.arange(h) * ch // h)[:, None], (np.arange(width) * cw // width)[None, :]]
    used, at = np.unique(q, return_inverse=True)
    z = depth_meters(used)
    d = np.minimum(np.maximum(k * z / s - z, w.distance[0]), w.distance[1])
    table = water_tables(d, w)
    return np.asarray(table[at.reshape(q.shape)[..., None], im, np.arange(3)], np.uint8)


def sized_depth(z: float, k: float, s: float, w: Water = POOL_WATER) -> float:
    """d for an object z meters away shown as if k times as far, then zoomed
    by s, so k·z/s away, of which z is already water. Pool water is the same
    everywhere, so the water between the camera and an object grows with its
    distance: a near object gets little and a far one more. Water a zoom in
    would take away can't be, so d stops at the range's least."""
    return min(max(k * z / s - z, w.distance[0]), w.distance[1])


def depth(rng: np.random.Generator, w: Water, z: float = 0.0, s: float = 1.0) -> float:
    """Draw d for an image whose nearest object is z meters away, 0 when
    unknown, and which Ultralytics' warp then zooms by s."""
    if w.farther > 0 and z > 0:
        return sized_depth(z, rng.uniform(1.0, w.farther), s, w)
    return rng.uniform(*w.distance)


def underwater(
    im: Image, rng: np.random.Generator, w: Water = POOL_WATER, near: float = 0.0, zoom: float = 1.0
) -> Image:
    return through_water(im, depth(rng, w, near, zoom), w)


class Sight(NamedTuple):
    """What tells how far away an image's objects are: each class's size in
    meters, 0 where unknown, and the image's focal length as a share of its
    width, 0 when unknown."""

    sizes: Sequence[float]
    focal: float


def nearest(
    boxes: npt.NDArray[np.float64], classes: Sequence[int], sight: Sight, w: int, h: int
) -> float:
    """How many meters the nearest object of known size is from the camera,
    for boxes as normalized x1, y1, x2, y2 in an image w by h pixels, or 0
    when there is none. An object whose longest side S spans p pixels is
    f·S/p away for a focal length of f pixels. A box's longer side is taken,
    since an object seen at a slant shrinks along one side only. The API's
    sight.go matches it."""
    if sight.focal <= 0:
        return 0.0
    near = 0.0
    for box, c in zip(np.clip(boxes, 0, 1).reshape(-1, 4), classes, strict=True):
        size = sight.sizes[c] if 0 <= c < len(sight.sizes) else 0.0
        if size <= 0:
            continue
        x1, y1, x2, y2 = (float(v) for v in box)
        side = max((x2 - x1) * w, (y2 - y1) * h)
        if side <= 0:
            continue
        z = sight.focal * w * size / side
        if near == 0 or z < near:
            near = z
    return near


class Sights(NamedTuple):
    """Each class's size in meters, 0 where unknown, and each video's focal
    length as a share of its frames' width, as the export's manifest gives
    them."""

    sizes: Sequence[float]
    focal: dict[int, float]

    @classmethod
    def of(cls, manifest: dict[str, Any]) -> "Sights":
        return cls(
            [float(s) for s in manifest.get("class_sizes") or []],
            {int(k): float(v) for k, v in (manifest.get("focal_lengths") or {}).items()},
        )

    def of_image(self, path: str) -> Sight:
        m = IMAGE_NAME.match(Path(path).stem)
        return Sight(self.sizes, self.focal.get(int(m[1]), 0.0) if m else 0.0)


# Exported images are named for their video and frame, v{video}_f{index}.
IMAGE_NAME = re.compile(r"v(\d+)_f")


class Zoom:
    """Draws each training sample's zoom before Krill's own effects see it,
    and has Ultralytics' RandomPerspective apply that zoom, so the water an
    image gets can match how far away the zoom makes its objects look.
    Ultralytics loads a sample's image, then any others mosaic adds, then
    warps them together, so the first load after a warp draws the zoom and
    the warp takes it."""

    def __init__(self) -> None:
        # RandomPerspective's zoom range, either way of 1, until it's hooked.
        self.scale: float | None = None
        self.pending: float | None = None

    def next(self) -> float:
        if self.scale is None:
            return 1.0
        if self.pending is None:
            self.pending = random.uniform(1 - self.scale, 1 + self.scale)
        return self.pending

    def hook(self, transforms: Any) -> None:
        """Make each RandomPerspective in transforms take the drawn zoom."""
        for t in perspectives(transforms):
            if getattr(t, "krill_zoom", False) or not isinstance(t.scale, (int, float)):
                continue
            self.scale = float(t.scale)
            t.get_params = self.taking(t, t.get_params)
            t.krill_zoom = True

    def taking(self, t: Any, get: Callable[[Any], Any]) -> Callable[[Any], Any]:
        scale = t.scale

        def get_params(labels: Any) -> Any:
            s = self.next()
            self.pending = None
            # A range of one value makes Ultralytics draw exactly it.
            t.scale = (s, s)
            try:
                return get(labels)
            finally:
                t.scale = scale

        return get_params


def perspectives(transforms: Any) -> list[Any]:
    """The RandomPerspective transforms in an Ultralytics pipeline, including
    those mosaic and mixup apply to the images they add."""
    out: list[Any] = []
    seen: set[int] = set()

    def walk(t: Any) -> None:
        if t is None or id(t) in seen:
            return
        seen.add(id(t))
        if type(t).__name__ == "RandomPerspective" and hasattr(t, "get_params"):
            out.append(t)
        for child in getattr(t, "transforms", None) or []:
            walk(child)
        walk(getattr(t, "pre_transform", None))

    walk(transforms)
    return out


def shadows(im: Image, rng: np.random.Generator) -> Image:
    """Soft blobs of light and shadow, like sun through the surface or the
    sub's own shadow."""
    h, w = im.shape[:2]
    gain = np.ones((h, w), np.float32)
    for _ in range(rng.integers(1, MAX_PATCHES + 1)):
        mask = np.zeros((h, w), np.float32)
        center = (int(rng.uniform(0, w)), int(rng.uniform(0, h)))
        axes = (int(rng.uniform(0.1, 0.5) * w), int(rng.uniform(0.1, 0.5) * h))
        cv2.ellipse(mask, center, axes, rng.uniform(0, 180), 0, 360, 1.0, -1)
        blur = (max(axes) // 2) * 2 + 1
        soft = cv2.GaussianBlur(mask, (blur, blur), 0)
        gain += soft * rng.uniform(-MAX_PATCH_GAIN, MAX_PATCH_GAIN)
    # Overlapping patches add up, and could otherwise black out a labeled
    # object or blow it out to white.
    gain = np.clip(gain, 1 - MAX_PATCH_GAIN, 1 + MAX_PATCH_GAIN)
    return to_image(im.astype(np.float32) * gain[..., None])


def noise(im: Image, rng: np.random.Generator) -> Image:
    sigma = rng.uniform(*NOISE_SIGMA)
    return to_image(im.astype(np.float32) + rng.normal(0.0, sigma, im.shape))


class Distractors:
    """Distractor images on disk, decoded as they are picked."""

    def __init__(self, paths: Sequence[Path]) -> None:
        self.paths = list(paths)
        self.cache: OrderedDict[Path, Image] = OrderedDict()
        self.cached_bytes = 0

    def pick(self, rng: np.random.Generator) -> Image | None:
        while self.paths:
            path = self.paths[rng.integers(len(self.paths))]
            im = self.load(path)
            if im is not None:
                return im
            log.warning("skipping unreadable distractor %s", path.name)
            self.paths.remove(path)
        return None

    def load(self, path: Path) -> Image | None:
        cached = self.cache.get(path)
        if cached is not None:
            self.cache.move_to_end(path)
            return cached
        raw = cv2.imread(str(path), cv2.IMREAD_COLOR)
        if raw is None:
            return None
        h, w = raw.shape[:2]
        r = DISTRACTOR_MAX_SIDE / max(h, w)
        if r < 1:
            raw = cv2.resize(raw, (round(w * r), round(h * r)), interpolation=cv2.INTER_AREA)
        im = np.asarray(raw, dtype=np.uint8)
        self.cache[path] = im
        self.cached_bytes += im.nbytes
        while self.cached_bytes > DISTRACTOR_CACHE_BYTES and len(self.cache) > 1:
            _, old = self.cache.popitem(last=False)
            self.cached_bytes -= old.nbytes
        return im


def cover(src: Image, h: int, w: int, rng: np.random.Generator) -> Image:
    """Scale src to cover h by w, keeping its aspect, and crop a random part."""
    sh, sw = src.shape[:2]
    r = max(h / sh, w / sw)
    rw, rh = max(w, round(sw * r)), max(h, round(sh * r))
    scaled = cv2.resize(src, (rw, rh), interpolation=cv2.INTER_AREA if r < 1 else cv2.INTER_LINEAR)
    x, y = rng.integers(rw - w + 1), rng.integers(rh - h + 1)
    return np.asarray(scaled[y : y + h, x : x + w], dtype=np.uint8)


def overlap(
    a: tuple[int, int, npt.NDArray[np.bool_]], b: tuple[int, int, npt.NDArray[np.bool_]]
) -> int:
    """How many pixels two masks share, each given with its top-left corner."""
    (ax, ay, am), (bx, by, bm) = a, b
    x0, y0 = max(ax, bx), max(ay, by)
    x1 = min(ax + am.shape[1], bx + bm.shape[1])
    y1 = min(ay + am.shape[0], by + bm.shape[0])
    if x1 <= x0 or y1 <= y0:
        return 0
    shared = am[y0 - ay : y1 - ay, x0 - ax : x1 - ax] & bm[y0 - by : y1 - by, x0 - bx : x1 - bx]
    return int(shared.sum())


def paste(
    im: Image,
    polygons: Sequence[Outline],
    distractor: Image,
    rng: np.random.Generator,
) -> tuple[Image, list[Outline], list[int]]:
    """Cut each polygon out of im and paste it, unchanged, at a random free
    spot on the distractor. Returns the new image, the pasted polygons, and
    the indices of the objects that found a spot, in their original order.

    Ultralytics' warp and color jitter run on the whole image afterwards, so
    resizing, rotating, or recoloring objects here as well would compound
    them: the same zoom twice, then mosaic, shrinks small objects to a few
    pixels."""
    h, w = im.shape[:2]
    canvas = cover(distractor, h, w, rng).astype(np.float32)
    # Each pasted object's mask and top-left corner, kept whole: later objects
    # may cover parts of earlier ones, and a map of which object was pasted
    # last at each pixel would undercount overlap with those.
    masks: list[tuple[int, int, npt.NDArray[np.bool_]]] = []
    placed: dict[int, Outline] = {}
    for i in rng.permutation(len(polygons)):
        p = np.asarray(polygons[i], np.float32).reshape(-1, 2)
        x0, y0 = np.maximum(np.floor(p.min(0)).astype(int) - FEATHER, 0)
        x1, y1 = np.minimum(np.ceil(p.max(0)).astype(int) + FEATHER + 1, (w, h))
        if x1 <= x0 or y1 <= y0:
            continue
        patch = im[y0:y1, x0:x1].astype(np.float32)
        ph, pw = patch.shape[:2]
        q = p - np.array([x0, y0], np.float32)
        hard = np.zeros((ph, pw), np.uint8)
        cv2.fillPoly(hard, [np.round(q).astype(np.int32)], 1)
        inside = hard > 0
        area = int(inside.sum())
        if area == 0:
            continue
        # Only the blur's outer half is kept, so the blend falls outside the
        # polygon and every labeled pixel is the object's.
        k = 2 * FEATHER + 1
        alpha = np.maximum(cv2.GaussianBlur(hard.astype(np.float32), (k, k), 0), hard)[..., None]

        for _ in range(PASTE_TRIES):
            ox, oy = int(rng.integers(w - pw + 1)), int(rng.integers(h - ph + 1))
            if any(
                overlap((ox, oy, inside), m) > MAX_PASTE_OVERLAP * min(area, int(m[2].sum()))
                for m in masks
            ):
                continue
            region = (slice(oy, oy + ph), slice(ox, ox + pw))
            canvas[region] = patch * alpha + canvas[region] * (1 - alpha)
            masks.append((ox, oy, inside))
            placed[int(i)] = q + np.array([ox, oy], np.float32)
            break
    kept = sorted(placed)
    return to_image(np.rint(canvas)), [placed[i] for i in kept], kept


def vary(
    im: Image,
    aug: export_pb2.Augmentation,
    rng: np.random.Generator,
    near: float = 0.0,
    zoom: float = 1.0,
    depth: Image | None = None,
) -> Image:
    """near is how many meters away the image's nearest object of known size
    is, 0 when unknown, zoom how much Ultralytics' warp will zoom it, and
    depth the image's depth codes, None when unknown."""
    if aug.aspect > 1:
        im = stretch(im, rng, aug.aspect)
    if im.ndim != 3 or im.shape[2] != 3:
        return im
    if rng.random() < aug.underwater:
        w = water_of(aug)
        if depth is not None and w.farther > 0 and rng.random() < w.by_depth:
            im = through_water_by_depth(im, depth, rng.uniform(1.0, w.farther), zoom, w)
        else:
            im = underwater(im, rng, w, near, zoom)
    if rng.random() < aug.shadows:
        im = shadows(im, rng)
    if rng.random() < aug.noise:
        im = noise(im, rng)
    return im


def ultralytics_args(aug: export_pb2.Augmentation) -> dict[str, float]:
    return {
        "degrees": aug.degrees,
        "translate": aug.translate,
        "scale": aug.scale,
        "shear": aug.shear,
        "perspective": aug.perspective,
        "hsv_h": aug.hsv_h,
        "hsv_s": aug.hsv_s,
        "hsv_v": aug.hsv_v,
        "fliplr": aug.fliplr,
        "flipud": aug.flipud,
        "mosaic": aug.mosaic,
    }


def trainer(
    base: type[Any],
    aug: export_pb2.Augmentation,
    distractors: Sequence[Path] = (),
    sights: Sights | None = None,
    depth: bool = False,
) -> type[Any]:
    """Subclass an Ultralytics trainer so its training images, and never its
    val images, go through paste and vary. depth says the export may have
    written images' depth beside them."""

    class Trainer(base):  # type: ignore[misc]
        def build_dataset(self, img_path: str, mode: str = "train", batch: Any = None) -> Any:
            dataset = super().build_dataset(img_path, mode, batch)
            if mode == "train":
                zoom = hooked(dataset)
                dataset.get_image_and_label = varied(dataset, aug, distractors, sights, zoom, depth)
            return dataset

    return Trainer


def hooked(dataset: Any) -> Zoom:
    """A Zoom hooked into the dataset's transforms, and into those it builds
    again when mosaic closes for the last epochs."""
    zoom = Zoom()
    build = dataset.build_transforms

    def build_transforms(hyp: Any = None) -> Any:
        transforms = build(hyp)
        zoom.hook(transforms)
        return transforms

    dataset.build_transforms = build_transforms
    zoom.hook(dataset.transforms)
    if zoom.scale is None:
        log.warning("no RandomPerspective to draw zooms for; water won't follow the zoom")
    return zoom


def shifted(
    keypoints: npt.NDArray[np.float32], by: npt.NDArray[np.float32], w: int, h: int
) -> npt.NDArray[np.float32]:
    """Move each object's (x, y, visibility) pixel keypoints by its own (x, y)
    offset. Keypoints that leave the image become unlabeled, as YOLO-pose
    labels can't place them outside it."""
    out = keypoints.copy()
    out[..., :2] += by[:, None, :]
    x, y = out[..., 0], out[..., 1]
    out[(out[..., 2] == 0) | (x < 0) | (x > w) | (y < 0) | (y > h)] = 0
    return out


def pasted(label: dict[str, Any], distractor: Image, rng: np.random.Generator) -> None:
    """Paste the objects of an Ultralytics label onto the distractor, keeping
    its instances in the box format and normalization they came in. OBB labels
    carry their corners as segments; detect and pose labels only boxes, and
    pose labels keypoints that move with their object."""
    im = label["img"]
    h, w = im.shape[:2]
    instances = label["instances"]
    box_format, normalized = instances._bboxes.format, instances.normalized
    instances.convert_bbox("xyxy")
    instances.denormalize(w, h)
    boxes = np.asarray(instances.bboxes, np.float32).reshape(-1, 4)
    segments = np.asarray(instances.segments, np.float32)
    oriented = len(segments) > 0 and len(segments) == len(boxes)
    if oriented:
        polygons = list(segments)
    else:
        polygons = [
            np.array([[x1, y1], [x2, y1], [x2, y2], [x1, y2]], np.float32)
            for x1, y1, x2, y2 in boxes
        ]

    im, moved, kept = paste(im, polygons, distractor, rng)

    points = np.stack(moved) if moved else np.zeros((0, 4, 2), np.float32)
    boxes = np.concatenate([points.min(1), points.max(1)], 1).astype(np.float32)
    if oriented:
        segments = points.astype(np.float32) if moved else segments[:0]
    keypoints = instances.keypoints
    if keypoints is not None:
        # paste only moves objects, so any corner gives an object's offset.
        by = np.array([m[0] - polygons[i][0] for m, i in zip(moved, kept, strict=True)])
        keypoints = shifted(
            np.asarray(keypoints, np.float32)[np.asarray(kept, int)],
            by.reshape(-1, 2).astype(np.float32),
            w,
            h,
        )
    out = type(instances)(boxes, segments, keypoints, bbox_format="xyxy", normalized=False)
    out.convert_bbox(box_format)
    if normalized:
        out.normalize(w, h)
    label["img"] = im
    label["cls"] = label["cls"][np.asarray(kept, int)]
    label["instances"] = out


def label_boxes(label: dict[str, Any]) -> npt.NDArray[np.float64]:
    """An Ultralytics label's boxes as normalized x1, y1, x2, y2, leaving the
    label as it is."""
    instances = label["instances"]
    b = np.asarray(instances.bboxes, np.float64).reshape(-1, 4)
    fmt = instances._bboxes.format
    if fmt == "xywh":
        b = np.concatenate([b[:, :2] - b[:, 2:] / 2, b[:, :2] + b[:, 2:] / 2], 1)
    elif fmt == "ltwh":
        b = np.concatenate([b[:, :2], b[:, :2] + b[:, 2:]], 1)
    if not instances.normalized:
        h, w = label["img"].shape[:2]
        b = b / np.array([w, h, w, h], np.float64)
    return b


def varied(
    dataset: Any,
    aug: export_pb2.Augmentation,
    distractors: Sequence[Path] = (),
    sights: Sights | None = None,
    zoom: Zoom | None = None,
    depth: bool = False,
) -> Callable[..., dict[str, Any]]:
    """Wrap the dataset's get_image_and_label, which both its own loading and
    Ultralytics' mosaic go through. Depth is read from beside each image
    when depth is set."""
    get: Callable[..., dict[str, Any]] = dataset.get_image_and_label
    library = Distractors(distractors) if distractors and aug.distractors > 0 else None

    def get_image_and_label(index: int, *args: Any, **kwargs: Any) -> dict[str, Any]:
        label = get(index, *args, **kwargs)
        # Ultralytics seeds the stdlib RNG in each dataloader worker, so this
        # differs between workers where a Generator made here would not.
        rng = np.random.default_rng(random.getrandbits(64))
        im = label["img"]
        codes = read_depth(label["im_file"]) if depth and "im_file" in label else None
        if (
            library is not None
            and im.ndim == 3
            and im.shape[2] == 3
            and rng.random() < aug.distractors
        ):
            distractor = library.pick(rng)
            if distractor is not None:
                pasted(label, distractor, rng)
                # The distractor around the pasted objects has no depth.
                codes = None
        near = 0.0
        if sights is not None and "im_file" in label:
            h, w = label["img"].shape[:2]
            classes = [int(c) for c in np.asarray(label["cls"]).reshape(-1)]
            near = nearest(label_boxes(label), classes, sights.of_image(label["im_file"]), w, h)
        s = zoom.next() if zoom is not None else 1.0
        label["img"] = vary(label["img"], aug, rng, near, s, codes)
        h, w = label["resized_shape"] = label["img"].shape[:2]
        h0, w0 = label["ori_shape"]
        label["ratio_pad"] = (h / h0, w / w0)
        return label

    return get_image_and_label
