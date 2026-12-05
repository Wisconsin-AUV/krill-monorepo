import io
import pickle
from typing import Any

import pytest

torch = pytest.importorskip("torch")
sam = pytest.importorskip("krill_worker.sam")

MODEL = "facebook/sam2.1-hiera-small"


def tracker() -> Any:
    """A SamTracker that has encoded one frame, without loading a model."""
    t = sam.SamTracker.__new__(sam.SamTracker)
    t.model_id = MODEL
    t._layout = sam.layout(features())
    return t


def features(dtype: Any = None, rows: int = 64) -> list[Any]:
    dtype = dtype or torch.float16
    return [torch.ones(rows, 1, 32, dtype=dtype), torch.ones(rows // 4, 1, 64, dtype=dtype)]


def saved(payload: Any) -> bytes:
    buf = io.BytesIO()
    torch.save(payload, buf)
    return buf.getvalue()


def test_load_embedding_reads_what_embed_saves() -> None:
    feats = tracker().load_embedding(saved({"model": MODEL, "vision_feats": features()}))
    assert [f.shape for f in feats] == [f.shape for f in features()]


@pytest.mark.parametrize(
    "data",
    [
        b"",
        b"not an embedding",
        saved({"model": MODEL, "vision_feats": features()})[:1000],
    ],
    ids=["empty", "garbage", "cut short"],
)
def test_load_embedding_rejects_corrupt_files(data: bytes) -> None:
    with pytest.raises((pickle.UnpicklingError, RuntimeError, EOFError)):
        tracker().load_embedding(data)


@pytest.mark.parametrize(
    "payload",
    [
        {"model": "facebook/sam2.1-hiera-tiny", "vision_feats": features()},
        {"vision_feats": features()},
        [features()],
        {"model": MODEL},
        {"model": MODEL, "vision_feats": features()[:1]},
        {"model": MODEL, "vision_feats": features(rows=16)},
        {"model": MODEL, "vision_feats": features(dtype=torch.float32)},
        {"model": MODEL, "vision_feats": [1, 2]},
    ],
    ids=[
        "other model",
        "no model",
        "not a dict",
        "no features",
        "missing level",
        "wrong shape",
        "wrong type",
        "not tensors",
    ],
)
def test_load_embedding_rejects_features_the_encoder_wouldnt_make(payload: Any) -> None:
    with pytest.raises(ValueError):
        tracker().load_embedding(saved(payload))


def test_load_embedding_rejects_before_any_frame_is_encoded() -> None:
    t = tracker()
    t._layout = None
    with pytest.raises(ValueError):
        t.load_embedding(saved({"model": MODEL, "vision_feats": features()}))
