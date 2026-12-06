import logging
import pickle
import shutil
import threading
from collections.abc import Iterable, Iterator, Sequence
from contextlib import contextmanager
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any, cast

import cv2
import numpy as np
import pytest
from krill.v1 import annotation_pb2, worker_pb2

from krill_worker.api import Api
from krill_worker.main import run_embed, run_track
from krill_worker.prelabelers import Frame
from krill_worker.track import Box, Embedding, Mask, Prompt

MODEL = "facebook/sam2.1-hiera-small"


class FakeApi:
    def __init__(self) -> None:
        self.embeds: list[worker_pb2.ReportEmbedRequest] = []
        self.tracks: list[worker_pb2.ReportTrackRequest] = []

    def report_embed(self, req: worker_pb2.ReportEmbedRequest) -> None:
        self.embeds.append(req)

    def report_track(self, req: worker_pb2.ReportTrackRequest) -> None:
        self.tracks.append(req)


class FakeTracker:
    """Embeds a frame as its brightness, so tests can tell frames apart."""

    model_id = MODEL
    supports_exemplars = False

    def __init__(self) -> None:
        self.seen: list[tuple[int, Embedding | None]] = []

    def embed(self, frame: Frame) -> bytes:
        return bytes([int(frame.mean())])

    def load_embedding(self, data: bytes) -> Embedding:
        if len(data) != 1:
            # What torch.load raises on a file that isn't one it saved.
            raise pickle.UnpicklingError("invalid load key")
        return [data[0]]

    def track(
        self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
    ) -> Iterator[Mask | None]:
        for frame, embedding in frames:
            self.seen.append((int(frame.mean()), embedding))
            yield None

    def features(self, frame: Frame) -> Embedding:
        raise AssertionError("not called")

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]:
        raise AssertionError("not called")

    def find_similar(self, frame: Frame, box: Box) -> list[Box]:
        raise AssertionError("not called")


def write_frames(tmp_path: Path, n: int) -> list[str]:
    urls = []
    for i in range(n):
        path = tmp_path / f"{i}.png"
        cv2.imwrite(str(path), np.full((8, 8, 3), 6 * i, np.uint8))
        urls.append(path.as_uri())
    return urls


def test_run_embed_uploads_each_frame_to_its_own_key(tmp_path: Path) -> None:
    n = 40
    urls = write_frames(tmp_path, n)
    task = worker_pb2.EmbedTask(
        id=3,
        frames=[
            worker_pb2.EmbedFrame(id=i, url=u, upload_url=f"put/{i}") for i, u in enumerate(urls)
        ],
    )
    uploads: dict[str, bytes] = {}
    api = FakeApi()

    run_embed(cast(Api, api), FakeTracker(), task, put=uploads.__setitem__)

    assert uploads == {f"put/{i}": bytes([6 * i]) for i in range(n)}
    assert [(r.task_id, r.model) for r in api.embeds] == [(3, MODEL)]


def test_run_track_uses_only_its_models_embeddings(tmp_path: Path) -> None:
    urls = write_frames(tmp_path, 3)
    (tmp_path / "e0").write_bytes(bytes([100]))
    (tmp_path / "e2").write_bytes(bytes([102]))
    frames = [
        worker_pb2.TaskFrame(id=0, url=urls[0], embedding_url=(tmp_path / "e0").as_uri()),
        # A missing embedding falls back to the encoder instead of failing.
        worker_pb2.TaskFrame(id=1, url=urls[1], embedding_url=(tmp_path / "e1").as_uri()),
        worker_pb2.TaskFrame(id=2, url=urls[2], embedding_url=(tmp_path / "e2").as_uri()),
    ]
    prompt = annotation_pb2.Point(x=0.5, y=0.5)

    tracker = FakeTracker()
    task = worker_pb2.TrackTask(id=1, frames=frames, point=prompt, embedding_model=MODEL)
    run_track(cast(Api, FakeApi()), tracker, task)
    assert tracker.seen == [(0, [100]), (6, None), (12, [102])]

    tracker = FakeTracker()
    task = worker_pb2.TrackTask(id=2, frames=frames, point=prompt, embedding_model="facebook/sam3")
    run_track(cast(Api, FakeApi()), tracker, task)
    assert tracker.seen == [(0, None), (6, None), (12, None)]


@contextmanager
def serve(root: Path) -> Iterator[str]:
    """Serve root over HTTP, so a deleted file is a 404 as from MinIO."""
    handler = partial(QuietHandler, directory=str(root))
    with ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_address[1]}"
        finally:
            server.shutdown()


class QuietHandler(SimpleHTTPRequestHandler):
    def log_message(self, format: str, *args: Any) -> None:
        pass


def test_run_track_encodes_frames_whose_embedding_is_unusable(
    tmp_path: Path, caplog: pytest.LogCaptureFixture
) -> None:
    urls = write_frames(tmp_path, 4)
    (tmp_path / "e0").write_bytes(bytes([100]))
    (tmp_path / "e2").write_bytes(b"PK\x03\x04 cut short")
    (tmp_path / "e3").write_bytes(bytes([103]))
    tracker = FakeTracker()
    api = FakeApi()
    with serve(tmp_path) as root, caplog.at_level(logging.INFO):
        frames = [
            worker_pb2.TaskFrame(id=i, url=u, embedding_url=f"{root}/e{i}")
            for i, u in enumerate(urls)
        ]
        task = worker_pb2.TrackTask(id=7, frames=frames, point=annotation_pb2.Point(x=0.5, y=0.5))
        task.embedding_model = MODEL
        run_track(cast(Api, api), tracker, task)

    assert tracker.seen == [(0, [100]), (6, None), (12, None), (18, [103])]
    assert api.tracks[-1].done
    warnings = [r.getMessage() for r in caplog.records if r.levelno == logging.WARNING]
    assert len(warnings) == 1
    assert "task 7" in warnings[0]
    assert "encoding 2 whose embedding was unusable" in caplog.records[-1].getMessage()


def test_run_track_finishes_when_embeddings_are_deleted_mid_task(
    tmp_path: Path, caplog: pytest.LogCaptureFixture
) -> None:
    n = 40
    urls = write_frames(tmp_path, n)
    embeddings = tmp_path / "embeddings"
    embeddings.mkdir()
    for i in range(n):
        (embeddings / f"{i}").write_bytes(bytes([100 + i]))

    class DeletingTracker(FakeTracker):
        def track(
            self, frames: Iterable[tuple[Frame, Embedding | None]], prompt: Prompt
        ) -> Iterator[Mask | None]:
            for i, mask in enumerate(super().track(frames, prompt)):
                if i == 0:
                    shutil.rmtree(embeddings)
                yield mask

    tracker = DeletingTracker()
    api = FakeApi()
    with serve(tmp_path) as root, caplog.at_level(logging.WARNING):
        frames = [
            worker_pb2.TaskFrame(id=i, url=u, embedding_url=f"{root}/embeddings/{i}")
            for i, u in enumerate(urls)
        ]
        task = worker_pb2.TrackTask(id=8, frames=frames, point=annotation_pb2.Point(x=0.5, y=0.5))
        task.embedding_model = MODEL
        run_track(cast(Api, api), tracker, task)

    assert [s for s, _ in tracker.seen] == [6 * i for i in range(n)]
    assert all(e in (None, [100 + i]) for i, (_, e) in enumerate(tracker.seen))
    assert tracker.seen[-1][1] is None
    assert api.tracks[-1].done
    assert len(caplog.records) == 1
    assert "404" in caplog.records[0].getMessage()
