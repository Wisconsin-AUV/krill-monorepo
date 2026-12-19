import gc
import logging
import os
import threading
import time
from collections import deque
from collections.abc import Callable, Iterable, Iterator, Sequence
from concurrent.futures import ThreadPoolExecutor
from typing import Any, Protocol

import cv2
import numpy as np
from krill.v1 import annotation_pb2, pipeline_pb2, pipeline_worker_pb2, worker_pb2

from krill_worker import __version__, depth, neural_depth, right_eye
from krill_worker.api import Api, ApiError
from krill_worker.frames import decode_frame, decode_full, fetch, prefetch, upload
from krill_worker.geometry import to_proto
from krill_worker.heartbeat import Heartbeat
from krill_worker.keypoints import (
    KeypointTracker,
    Schema,
    Segment,
    find_print,
    from_proto,
    load_design,
    shown,
    turn_of,
)
from krill_worker.keypoints import to_proto as keypoints_proto
from krill_worker.logs import LogBuffer
from krill_worker.models import ModelLoadError, Models
from krill_worker.orient import fit, gravity_of, load_reference
from krill_worker.pipeline import YoloModels, run_inspect, run_prelabel, run_preview
from krill_worker.prelabelers import Frame
from krill_worker.prelabelers.plugins import PLUGINS
from krill_worker.stats import accelerator, gpu_stats
from krill_worker.stereo import Dropped, Found, Rect, find, pixel_rect
from krill_worker.track import (
    Box,
    BoxPrompt,
    CutOff,
    Embedding,
    Mask,
    PointPrompt,
    Prompt,
    mask_box,
)
from krill_worker.train import run_train

log = logging.getLogger(__name__)

REPORT_EVERY = 2.0
RETRY_DELAY = 5.0


class Tracker(Protocol):
    model_id: str
    supports_exemplars: bool

    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]: ...

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]: ...

    def features(self, frame: Frame) -> Embedding: ...

    def find_similar(self, frame: Frame, box: Box) -> list[Box]: ...

    def embed(self, frame: Frame) -> bytes: ...

    def load_embedding(self, data: bytes) -> Embedding: ...


# A frame's depth in millimetres and its invalid flags, as depth.decode reads them.
Depth = tuple[depth.DepthMm, depth.Flags]


class TaskCancelledError(Exception):
    """The API stopped waiting on the task, so its results would be thrown away."""


def segmenter(tracker: Tracker, frame: Frame, embedding: Embedding | None) -> Segment:
    """SAM's mask of a box on frame. The frame is encoded on the first box
    asked for, unless its embedding is given, and never again."""
    features = embedding

    def segment(box: Box) -> Mask | None:
        nonlocal features
        if features is None:
            features = tracker.features(frame)
        return tracker.segment(frame, [BoxPrompt(box)], features)[0]

    return segment


def never() -> bool:
    return False


class Unusable:
    """Counts a task's frames whose embedding couldn't be used, warning only
    about the first, since a clip whose embeddings were deleted would
    otherwise log every frame."""

    def __init__(self, task_id: int) -> None:
        self.task_id = task_id
        self.count = 0
        self._lock = threading.Lock()

    def add(self, frame_id: int, error: Exception) -> None:
        with self._lock:
            self.count += 1
            if self.count > 1:
                return
        log.warning(
            "task %d: embedding of frame %d unusable, encoding it and any others like it: %s: %s",
            self.task_id,
            frame_id,
            type(error).__name__,
            error,
        )


def run_track(
    api: Api, tracker: Tracker, task: worker_pb2.TrackTask, cancelled: Callable[[], bool] = never
) -> None:
    prompt: Prompt
    if task.HasField("point"):
        prompt = PointPrompt(task.point.x, task.point.y)
    else:
        b = task.box
        prompt = BoxPrompt((b.x, b.y, b.width, b.height))

    use_embeddings = task.embedding_model == tracker.model_id
    unusable = Unusable(task.id)
    eyes = task.stereo if task.HasField("stereo") else None

    def load(
        f: worker_pb2.TaskFrame,
    ) -> tuple[Frame, Embedding | None, Depth | None, right_eye.View | None]:
        frame = decode_frame(fetch(f.url))
        d = depth_of(f)
        view = load_view(f, d) if eyes is not None else None
        return frame, embedding_of(f), d, view

    def embedding_of(f: worker_pb2.TaskFrame) -> Embedding | None:
        if not (use_embeddings and f.embedding_url):
            return None
        try:
            return tracker.load_embedding(fetch(f.embedding_url))
        # An embedding only saves running the encoder, so whatever went wrong
        # with it, whether deleted, cut short, or from another model, costs
        # time rather than the track.
        except Exception as e:
            unusable.add(f.id, e)
            return None

    reference = None
    if task.oriented and task.reference_url:
        reference = load_reference(fetch(task.reference_url))
    schema = Schema.of(task.keypoint_count, task.quads)
    keypoints: KeypointTracker | None = None
    # SAM segments the sheet under a print on every frame from the same image
    # features tracking takes, so frames without stored ones are encoded once
    # for both, rather than again for the sheet.
    sheets = schema.reference is not None and bool(task.reference_url)
    # The tracker takes the frames, so the ones it was given wait here for
    # fitting rotated boxes and keypoints to them.
    given: deque[tuple[Frame, Embedding | None, Depth | None, right_eye.View | None]] = deque()

    def feed() -> Iterator[tuple[Frame, Embedding | None]]:
        for frame, embedding, d, view in prefetch(load, task.frames):
            if embedding is None and sheets:
                embedding = tracker.features(frame)
            given.append((frame, embedding, d, view))
            yield frame, embedding

    right = None
    if eyes is not None:
        geometry = right_eye.Stereo(eyes.focal_length, eyes.baseline_m)
        right = right_eye.RightEye(tracker, geometry, schema if schema.count else None)

    start = last_report = time.monotonic()
    batch: list[worker_pb2.TrackedBox] = []
    found = 0
    cut_off = CutOff()
    for f, mask in zip(task.frames, tracker.track(feed(), prompt), strict=True):
        if cancelled():
            raise TaskCancelledError
        frame_id = f.id
        frame, embedding, d, view = given.popleft()
        if mask is not None and d is not None:
            mask = depth.trim(mask, *d)
        segment = segmenter(tracker, frame, embedding)
        if schema.count and keypoints is None:
            keypoints = start_keypoints(tracker, task, schema, frame, mask, segment)
            if right is not None:
                right.design = keypoints.design
        points = None
        labeled = None
        if keypoints is not None:
            # Stepped on every frame, so keypoints follow the object through
            # frames where its box is dropped.
            turn = turn_of(f.turn, frame.shape) if f.HasField("turn") else None
            points = keypoints.step(frame, mask, segment, turn)
            if f.keypoints:
                labeled = from_proto(f.keypoints, schema.count, frame.shape)
                keypoints.anchor(labeled)
                points = keypoints.shown()
        check = None
        if right is not None and view is None:
            log.warning("frame %d has no right eye or depth, so the eyes aren't compared", f.id)
            right = None
        if right is not None and view is not None:
            check = right.step(mask, points, view, segmenter(tracker, view.right, None))
            if labeled is not None:
                right.anchor(labeled)
        box = None if mask is None else mask_box(mask)
        if box is not None and not cut_off(box):
            corners = fit(frame, box, mask, reference) if task.oriented else None
            kps = [] if points is None else keypoints_proto(points, frame.shape)
            tracked = worker_pb2.TrackedBox(frame_id=frame_id, box=to_proto(box, corners, kps))
            if check is not None and check != right_eye.Check():
                tracked.eyes.CopyFrom(eye_check(check))
            batch.append(tracked)
            found += 1
        if time.monotonic() - last_report >= REPORT_EVERY:
            api.report_track(
                worker_pb2.ReportTrackRequest(task_id=task.id, model=tracker.model_id, boxes=batch)
            )
            batch = []
            last_report = time.monotonic()
    api.report_track(
        worker_pb2.ReportTrackRequest(
            task_id=task.id, model=tracker.model_id, boxes=batch, done=True
        )
    )
    elapsed = time.monotonic() - start
    log.info(
        "tracked task %d: object on %d of %d frames in %.1fs%s",
        task.id,
        found,
        len(task.frames),
        elapsed,
        f", encoding {unusable.count} whose embedding was unusable" if unusable.count else "",
    )


def depth_of(f: worker_pb2.TaskFrame) -> Depth | None:
    """The frame's depth and why each pixel has none, or None when the task
    has none for it or it can't be read, which leaves SAM's mask untrimmed."""
    if not (f.depth_url and f.depth_mask_url):
        return None
    try:
        return depth.decode(fetch(f.depth_url), fetch(f.depth_mask_url))
    except (OSError, ValueError) as e:
        log.warning("depth for frame %d unusable, keeping SAM's mask: %s", f.id, e)
        return None


def load_view(f: worker_pb2.TaskFrame, d: Depth | None) -> right_eye.View | None:
    """The right eye's frame and the depth, or None when either is missing,
    which only stops comparing the eyes."""
    if not f.right_url or d is None:
        return None
    try:
        right = decode_frame(fetch(f.right_url))
    except (OSError, ValueError) as e:
        log.warning("right eye of frame %d unusable: %s", f.id, e)
        return None
    return right_eye.View(right, *d)


def eye_check(check: right_eye.Check) -> annotation_pb2.EyeCheck:
    out = annotation_pb2.EyeCheck()
    if check.masks is not None:
        out.masks = check.masks
    if check.keypoints is not None:
        out.keypoints = check.keypoints
    return out


def start_keypoints(
    tracker: Tracker,
    task: worker_pb2.TrackTask,
    schema: Schema,
    frame: Frame,
    mask: Mask | None,
    segment: Segment,
) -> KeypointTracker:
    """Keypoints on the prompt frame: the ones the labeler placed, plus the
    quad they pointed at.

    A printed quad is found inside the object's mask rather than SAM's mask
    of the point, since a click on a print lands on its design more often
    than on bare paper, and SAM then segments only the design.
    """
    design = None
    if task.reference_url and schema.reference is not None:
        design = load_design(fetch(task.reference_url))
    if task.HasField("box"):
        start = from_proto(task.box.keypoints, schema.count, frame.shape)
    else:
        start = np.zeros((schema.count, 3))
    earlier = [from_proto(k.keypoints, schema.count, frame.shape) for k in task.labeled_before]
    keypoints = KeypointTracker(schema, design, start, earlier)
    if task.HasField("fill") and 0 <= task.fill.quad < len(schema.quads):
        surface = mask
        if not (schema.quads[task.fill.quad].reference and design is not None):
            point = PointPrompt(task.fill.point.x, task.fill.point.y)
            surface = tracker.segment(frame, [point])[0]
        if surface is not None and surface.any():
            keypoints.fill(frame, task.fill.quad, surface, segment)
    return keypoints


def run_orient(
    api: Api,
    task: worker_pb2.OrientTask,
    tracker: Tracker | None = None,
    cancelled: Callable[[], bool] = never,
) -> None:
    if task.keypoint_count:
        if tracker is None:
            raise ValueError("fitting keypoints needs SAM")
        run_fit_keypoints(api, task, tracker, cancelled)
        return
    reference = load_reference(fetch(task.reference_url)) if task.reference_url else None
    if reference is None and tracker is None:
        raise ValueError("fitting rotated boxes without a reference design needs SAM")
    start = last_report = time.monotonic()
    batch: list[worker_pb2.OrientBox] = []
    found = total = 0
    frames = prefetch(lambda f: decode_frame(fetch(f.frame.url)), task.frames)
    for f, frame in zip(task.frames, frames, strict=True):
        if cancelled():
            raise TaskCancelledError
        boxes = [(b.box.x, b.box.y, b.box.width, b.box.height) for b in f.boxes]
        gravity = gravity_of(f.gravity, frame.shape) if f.HasField("gravity") else None
        masks: list[Mask | None] = (
            tracker.segment(frame, [BoxPrompt(b) for b in boxes])
            if tracker is not None and reference is None
            else [None] * len(boxes)
        )
        for b, box, mask in zip(f.boxes, boxes, masks, strict=True):
            total += 1
            if reference is None and mask is None:
                continue
            corners = fit(frame, box, mask, reference, gravity)
            if corners is not None:
                batch.append(
                    worker_pb2.OrientBox(annotation_id=b.annotation_id, box=to_proto(box, corners))
                )
                found += 1
        if time.monotonic() - last_report >= REPORT_EVERY:
            api.report_orient(worker_pb2.ReportOrientRequest(task_id=task.id, boxes=batch))
            batch = []
            last_report = time.monotonic()
    api.report_orient(worker_pb2.ReportOrientRequest(task_id=task.id, boxes=batch, done=True))
    log.info(
        "oriented task %d: fit %d of %d boxes in %.1fs",
        task.id,
        found,
        total,
        time.monotonic() - start,
    )


def run_fit_keypoints(
    api: Api,
    task: worker_pb2.OrientTask,
    tracker: Tracker,
    cancelled: Callable[[], bool] = never,
) -> None:
    """Find the reference design's quad in each box.

    The print is looked for inside SAM's mask of the object, not the whole
    box, since bright floor in a box's corners can join the paper and turn
    the design the wrong way.
    """
    schema = Schema.of(task.keypoint_count, task.quads)
    q = schema.reference
    if q is None or not task.reference_url:
        raise ValueError("fitting keypoints needs a reference quad and its design")
    design = load_design(fetch(task.reference_url))
    start = last_report = time.monotonic()
    batch: list[worker_pb2.OrientBox] = []
    found = total = 0
    frames = prefetch(lambda f: decode_frame(fetch(f.frame.url)), task.frames)
    for f, frame in zip(task.frames, frames, strict=True):
        if cancelled():
            raise TaskCancelledError
        gray = np.asarray(cv2.cvtColor(frame, cv2.COLOR_RGB2GRAY), np.uint8)
        boxes = [(b.box.x, b.box.y, b.box.width, b.box.height) for b in f.boxes]
        gravity = gravity_of(f.gravity, frame.shape) if f.HasField("gravity") else None
        embedding = tracker.features(frame)
        masks = tracker.segment(frame, [BoxPrompt(b) for b in boxes], embedding)
        segment = segmenter(tracker, frame, embedding)
        for b, box, mask in zip(f.boxes, boxes, masks, strict=True):
            total += 1
            if mask is None or not mask.any():
                continue
            fit_print = find_print(frame, gray, mask, design, None, segment, gravity)
            if fit_print is None:
                continue
            corners, visibility = fit_print
            points = np.zeros((schema.count, 3))
            for i, c, v in zip(q.corners, corners, visibility, strict=True):
                points[i] = (c[0], c[1], v)
            points = shown(points, schema)
            batch.append(
                worker_pb2.OrientBox(
                    annotation_id=b.annotation_id,
                    box=to_proto(box, keypoints=keypoints_proto(points, frame.shape)),
                )
            )
            found += 1
        if time.monotonic() - last_report >= REPORT_EVERY:
            api.report_orient(worker_pb2.ReportOrientRequest(task_id=task.id, boxes=batch))
            batch = []
            last_report = time.monotonic()
    api.report_orient(worker_pb2.ReportOrientRequest(task_id=task.id, boxes=batch, done=True))
    log.info(
        "fit keypoints task %d: %d of %d boxes in %.1fs",
        task.id,
        found,
        total,
        time.monotonic() - start,
    )


def right_eye_box(
    box: annotation_pb2.Box, found: Found, shape: tuple[int, ...]
) -> annotation_pb2.Box:
    """box moved to the right eye as found says."""
    w = shape[1]

    def move(x: float) -> float:
        return x - found.shift_at(x * w) / w

    x0, x1 = move(box.x), move(box.x + box.width)
    if found.right_edge is not None:
        x1 = found.right_edge / w
    out = annotation_pb2.Box(x=x0, y=box.y, width=x1 - x0, height=box.height)
    for c in box.corners:
        out.corners.append(annotation_pb2.Point(x=move(c.x), y=c.y))
    if found.keypoints is not None:
        out.keypoints.extend(keypoints_proto(found.keypoints, shape))
    return out


def run_stereo(
    api: Api,
    tracker: Tracker,
    task: worker_pb2.StereoTask,
    cancelled: Callable[[], bool] = never,
) -> None:
    """Find each box of a frame's left eye in its right eye, at full size since
    the rows have to line up to a pixel."""

    def load(f: worker_pb2.StereoFrame) -> tuple[Frame, Frame]:
        return decode_frame(fetch(f.left_url), None), decode_frame(fetch(f.right_url), None)

    def segment(frame: Frame, rects: Sequence[Rect]) -> list[Mask | None]:
        h, w = frame.shape[:2]
        prompts: list[Prompt] = [
            BoxPrompt((x0 / w, y0 / h, (x1 - x0) / w, (y1 - y0) / h)) for x0, y0, x1, y1 in rects
        ]
        return tracker.segment(frame, prompts) if prompts else []

    start = last_report = time.monotonic()
    batch: list[worker_pb2.StereoMatch] = []
    found = total = 0
    for f, (left, right) in zip(task.frames, prefetch(load, task.frames), strict=True):
        if cancelled():
            raise TaskCancelledError
        if left.shape != right.shape:
            raise ValueError(f"frame {f.frame_id}'s eyes differ in size")
        shape = left.shape
        rects = [pixel_rect((b.box.x, b.box.y, b.box.width, b.box.height), shape) for b in f.boxes]
        points = [
            from_proto(b.box.keypoints, len(b.box.keypoints), shape) if b.box.keypoints else None
            for b in f.boxes
        ]
        for b, res in zip(f.boxes, find(left, right, rects, points, segment), strict=True):
            total += 1
            if isinstance(res, Dropped):
                batch.append(
                    worker_pb2.StereoMatch(annotation_id=b.annotation_id, dropped=res.reason)
                )
                continue
            found += 1
            batch.append(
                worker_pb2.StereoMatch(
                    annotation_id=b.annotation_id,
                    box=right_eye_box(b.box, res, shape),
                    disparity=res.shift_at((b.box.x + b.box.width / 2) * shape[1]),
                )
            )
        if time.monotonic() - last_report >= REPORT_EVERY:
            api.report_stereo(
                worker_pb2.ReportStereoRequest(
                    task_id=task.id, model=tracker.model_id, matches=batch
                )
            )
            batch = []
            last_report = time.monotonic()
    api.report_stereo(
        worker_pb2.ReportStereoRequest(
            task_id=task.id, model=tracker.model_id, matches=batch, done=True
        )
    )
    log.info(
        "stereo task %d: found %d of %d boxes in the right eye in %.1fs",
        task.id,
        found,
        total,
        time.monotonic() - start,
    )


def run_exemplar(api: Api, tracker: Tracker, task: worker_pb2.ExemplarTask) -> None:
    if not tracker.supports_exemplars:
        raise ValueError(
            f"Finding similar objects needs a SAM 3 model, but the GPU worker runs "
            f"{tracker.model_id}. Choose SAM 3 as the SAM model in the admin panel."
        )
    start = time.monotonic()
    frame = decode_frame(fetch(task.frame.url))
    b = task.box
    found = tracker.find_similar(frame, (b.x, b.y, b.width, b.height))
    boxes = [annotation_pb2.Box(x=x, y=y, width=w, height=h) for x, y, w, h in found]
    api.report_exemplars(
        worker_pb2.ReportExemplarsRequest(task_id=task.id, model=tracker.model_id, boxes=boxes)
    )
    elapsed = time.monotonic() - start
    log.info("exemplar task %d: found %d objects in %.1fs", task.id, len(boxes), elapsed)


def run_embed(
    api: Api,
    tracker: Tracker,
    task: worker_pb2.EmbedTask,
    put: Callable[[str, bytes], None] = upload,
    cancelled: Callable[[], bool] = never,
) -> None:
    start = time.monotonic()
    frames = prefetch(lambda f: decode_frame(fetch(f.url)), task.frames)
    with ThreadPoolExecutor(4) as uploads:
        pending = []
        for f, frame in zip(task.frames, frames, strict=True):
            if cancelled():
                raise TaskCancelledError
            pending.append(uploads.submit(put, f.upload_url, tracker.embed(frame)))
        for p in pending:
            p.result()
    api.report_embed(worker_pb2.ReportEmbedRequest(task_id=task.id, model=tracker.model_id))
    log.info(
        "embedded task %d: %d frames in %.1fs",
        task.id,
        len(task.frames),
        time.monotonic() - start,
    )


def depth_matcher() -> neural_depth.Matcher | None:
    """The learned matcher depth tasks use when KRILL_DEPTH_MATCHER is
    "neural", loaded on the first one; None for "sgbm", the default."""
    global _depth_matcher
    name = os.environ.get("KRILL_DEPTH_MATCHER", "sgbm").strip().lower()
    if name in ("", "sgbm"):
        return None
    if name != "neural":
        raise ValueError(f"KRILL_DEPTH_MATCHER is {name!r}: it takes sgbm or neural")
    if _depth_matcher is None:
        try:
            _depth_matcher = neural_depth.NeuralMatcher()
        except Exception as e:
            raise ModelLoadError(neural_depth.NeuralMatcher.model_id, e) from e
        log.info("neural depth on %s: %s", _depth_matcher.device, _depth_matcher.model_id)
    return _depth_matcher


_depth_matcher: neural_depth.NeuralMatcher | None = None


def run_depth(
    api: Api,
    task: worker_pb2.DepthTask,
    put: Callable[[str, bytes, str], None] = upload,
    cancelled: Callable[[], bool] = never,
    matcher: neural_depth.Matcher | None = None,
) -> None:
    """Depth for the task's frames, from SGBM or from matcher when given."""
    start = time.monotonic()
    s = task.settings
    settings = depth.Settings(
        scale=s.scale,
        num_disparities=s.num_disparities,
        block_size=s.block_size,
        wls_lambda=s.wls_lambda,
        wls_sigma=s.wls_sigma,
        min_confidence=s.min_confidence,
    )
    housing_left = depth.load_mask(task.housing_left)
    housing_right = depth.load_mask(task.housing_right)
    pairs = prefetch(
        lambda f: (decode_full(fetch(f.left_url)), decode_full(fetch(f.right_url))), task.frames
    )
    valid = 0.0
    with ThreadPoolExecutor(4) as uploads:
        pending = []
        for f, (left, right) in zip(task.frames, pairs, strict=True):
            if cancelled():
                raise TaskCancelledError
            if matcher is None:
                mm, flags, _ = depth.compute(
                    left,
                    right,
                    task.focal_length,
                    task.baseline_m,
                    settings,
                    housing_left,
                    housing_right,
                )
            else:
                mm, flags = neural_depth.compute(
                    left,
                    right,
                    task.focal_length,
                    task.baseline_m,
                    settings,
                    matcher,
                    housing_left,
                    housing_right,
                )
            valid += float((flags == 0).mean())
            depth_png, mask_png = depth.encode(mm, flags)
            pending.append(uploads.submit(put, f.depth_upload_url, depth_png, "image/png"))
            pending.append(uploads.submit(put, f.mask_upload_url, mask_png, "image/png"))
        for p in pending:
            p.result()
    api.report_depth(worker_pb2.ReportDepthRequest(task_id=task.id))
    log.info(
        "depth task %d: %d frames, %.0f%% valid, in %.1fs",
        task.id,
        len(task.frames),
        100 * valid / max(len(task.frames), 1),
        time.monotonic() - start,
    )


Task = (
    worker_pb2.TrackTask
    | worker_pb2.ExemplarTask
    | worker_pb2.EmbedTask
    | worker_pb2.DepthTask
    | worker_pb2.OrientTask
    | worker_pb2.StereoTask
    | pipeline_pb2.TrainTask
    | pipeline_pb2.PrelabelTask
    | pipeline_pb2.PreviewTask
    | pipeline_pb2.InspectTask
)


def run_task(
    api: Api,
    tracker: Tracker,
    res: worker_pb2.NextTaskResponse,
    cancelled: Callable[[], bool] = never,
) -> None:
    kind = res.WhichOneof("task")
    if kind is None:
        return
    task: Task = getattr(res, kind)
    try:
        if kind == "track":
            run_track(api, tracker, res.track, cancelled)
        elif kind == "exemplar":
            run_exemplar(api, tracker, res.exemplar)
        elif kind == "embed":
            run_embed(api, tracker, res.embed, cancelled=cancelled)
        elif kind == "orient":
            run_orient(api, res.orient, tracker, cancelled)
        elif kind == "stereo":
            run_stereo(api, tracker, res.stereo, cancelled)
        else:
            raise ValueError(f"this worker cannot run {kind} tasks")
    except TaskCancelledError:
        log.info("stopped task %d", task.id)
    except ApiError as e:
        log.warning("task %d dropped by the API: %s", task.id, e)
    except Exception as e:
        log.exception("task %d failed", task.id)
        fail(api, task.id, str(e))


def fail(api: Api, task_id: int, error: str) -> None:
    try:
        api.fail_task(task_id, error)
    except (ApiError, OSError):
        log.exception("report failure for task %d", task_id)


def serve(
    api: Api,
    models: Models[Any],
    yolo: YoloModels,
    heartbeat: Heartbeat,
    res: worker_pb2.NextTaskResponse,
) -> None:
    """Run the task, loading the SAM model first for the tasks that need it.

    Training serves the tasks that come in meanwhile through this too, so
    they nest inside it.
    """
    kind = res.WhichOneof("task")
    if kind is None:
        return
    task: Task = getattr(res, kind)
    with heartbeat.working(task.id):
        try:
            if kind == "train":
                run_train(api, res.train, lambda r: serve(api, models, yolo, heartbeat, r))
            elif kind == "prelabel":
                run_prelabel(api, res.prelabel, yolo)
            elif kind == "preview":
                run_preview(api, res.preview)
            elif kind == "inspect":
                run_inspect(api, res.inspect)
            elif kind == "depth":
                run_depth(api, res.depth, cancelled=heartbeat.cancelled, matcher=depth_matcher())
            elif kind == "orient" and res.orient.reference_url and not res.orient.keypoint_count:
                run_orient(api, res.orient, cancelled=heartbeat.cancelled)
            else:
                models.run(lambda tracker: run_task(api, tracker, res, heartbeat.cancelled))
        except ModelLoadError as e:
            log.exception("task %d failed", task.id)
            fail(api, task.id, str(e))
        except ApiError as e:
            log.warning("task %d dropped by the API: %s", task.id, e)
        except Exception as e:
            log.exception("task %d failed", task.id)
            fail(api, task.id, str(e))


def register_prelabelers(api: Api) -> bool:
    """Offer the CV plugins to the admin panel. Returns whether it worked."""
    req = pipeline_worker_pb2.RegisterPrelabelersRequest(
        prelabelers=[p.spec() for p in PLUGINS.values()]
    )
    try:
        api.register_prelabelers(req)
    except (ApiError, OSError) as e:
        log.warning("register pre-labelers: %s", e)
        return False
    return True


def main() -> None:
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
    logging.getLogger("httpx").setLevel(logging.WARNING)
    logs = LogBuffer()
    logging.getLogger().addHandler(logs)
    log.info("krill-worker %s starting", __version__)
    # Imported here so everything else works without torch installed.
    import torch

    from krill_worker.sam import SamTracker

    def load(model_id: str) -> SamTracker:
        tracker = SamTracker(model_id)
        tracker.warm_up()
        return tracker

    def memory() -> tuple[int, int]:
        if not torch.cuda.is_available():
            return 0, 0
        return torch.cuda.memory_allocated(), torch.cuda.memory_reserved()

    def release() -> None:
        gc.collect()
        if torch.cuda.is_available():
            torch.cuda.empty_cache()

    api = Api(
        os.environ.get("KRILL_API_URL", "http://localhost:8080"), os.environ["KRILL_WORKER_TOKEN"]
    )
    pinned = os.environ.get("KRILL_SAM_MODEL", "").strip()
    models = Models(load, pinned, memory, release)
    heartbeat = Heartbeat(api, models, accelerator(torch), lambda: gpu_stats(torch), logs)
    # One heartbeat first, so the worker loads the model the API asks for.
    try:
        heartbeat.beat()
    except (ApiError, OSError) as e:
        log.warning("first heartbeat failed, loading %s: %s", models.wanted, e)
    heartbeat.start()
    models.warm_up()

    yolo = YoloModels()
    registered = False
    while True:
        models.sync()
        registered = registered or register_prelabelers(api)
        try:
            res = api.next_task()
        except (ApiError, OSError) as e:
            log.warning("poll failed, retrying in %.0fs: %s", RETRY_DELAY, e)
            time.sleep(RETRY_DELAY)
            continue
        serve(api, models, yolo, heartbeat, res)


if __name__ == "__main__":
    main()
