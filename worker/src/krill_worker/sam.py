import io
import warnings
from collections.abc import Iterable, Iterator, Sequence
from typing import Any

import numpy as np
import torch
from torch.nn.attention import SDPBackend, sdpa_kernel
from transformers import (
    Sam2VideoModel,
    Sam2VideoProcessor,
    Sam3Model,
    Sam3Processor,
    Sam3TrackerVideoModel,
    Sam3TrackerVideoProcessor,
)

from krill_worker import attention
from krill_worker.models import supports_exemplars
from krill_worker.prelabelers import Frame
from krill_worker.track import Box, Embedding, Mask, PointPrompt, Prompt

# Score a found object needs to be proposed. Labelers delete false positives,
# so this leans toward recall.
EXEMPLAR_THRESHOLD = 0.4


def attention_implementation(device: str) -> str:
    """Pick our fp16 attention when SDPA has no fused kernel for the GPU.

    SDPA's math fallback upcasts to fp32, which makes SAM's memory attention
    about half as fast as fp16 attention on cards like the RX 6600.
    """
    q = torch.zeros(1, 1, 8, 64, device=device, dtype=torch.float16)
    try:
        with (
            warnings.catch_warnings(action="ignore"),
            sdpa_kernel([SDPBackend.FLASH_ATTENTION, SDPBackend.EFFICIENT_ATTENTION]),
        ):
            torch.nn.functional.scaled_dot_product_attention(q, q, q)
    except RuntimeError:
        return attention.register()
    return "sdpa"


Layout = list[tuple[tuple[int, ...], torch.dtype]]


def layout(feats: Embedding) -> Layout:
    return [(tuple(f.shape), f.dtype) for f in feats]


class SamTracker:
    """Tracks one object through streamed frames with SAM 3 or SAM 2.1."""

    def __init__(self, model_id: str, device: str = "cuda") -> None:
        sam3 = supports_exemplars(model_id)
        model_cls = Sam3TrackerVideoModel if sam3 else Sam2VideoModel
        processor_cls = Sam3TrackerVideoProcessor if sam3 else Sam2VideoProcessor
        self.model_id = model_id
        self.device = device
        self.supports_exemplars = sam3
        self._attn = attention_implementation(device)
        self._detector: Any = None
        self._detector_processor: Any = None
        self.model = model_cls.from_pretrained(
            model_id, dtype=torch.float16, attn_implementation=self._attn
        )
        self.model = self.model.to(device).eval()
        self.processor = processor_cls.from_pretrained(model_id)
        config = self.model.config
        self.memory_frames = max(config.num_maskmem, config.max_object_pointers_in_encoder)
        self._position_embeddings: list[Any] | None = None
        self._layout: Layout | None = None

    def warm_up(self) -> None:
        """Embed and track a blank clip so ROCm compiles its kernels before the first click."""
        frame = np.zeros((576, 1024, 3), dtype=np.uint8)
        embedding = self.load_embedding(self.embed(frame))
        for _ in self.track([(frame, embedding), (frame, None)], PointPrompt(0.5, 0.5)):
            pass

    def embed(self, frame: Frame) -> bytes:
        """Serialize the frame's image features as the tracker's vision cache expects them."""
        buf = io.BytesIO()
        torch.save({"model": self.model_id, "vision_feats": self.features(frame)}, buf)
        return buf.getvalue()

    def features(self, frame: Frame) -> Embedding:
        """The frame's image features, which track and segment take to skip the encoder."""
        inputs = self.processor(images=frame, device=self.device, return_tensors="pt")
        with torch.inference_mode():
            out = self.model.get_image_features(
                inputs.pixel_values.to(torch.float16), return_dict=True
            )
        # Position embeddings depend only on the input size, which the
        # processor fixes, so they are kept once in memory instead of in every
        # file where they would be five times the size of the features.
        if self._position_embeddings is None:
            self._position_embeddings = list(out.fpn_position_encoding)
        feats = [
            f.to("cpu").clone(memory_format=torch.contiguous_format) for f in out.fpn_hidden_states
        ]
        if self._layout is None:
            self._layout = layout(feats)
        return feats

    def load_embedding(self, data: bytes) -> Embedding:
        """The image features embed stored.

        Raises when data isn't features of the shapes this model's encoder
        makes, which tracking would otherwise only find out inside the model.
        """
        payload = torch.load(io.BytesIO(data), map_location="cpu", weights_only=True)
        model = payload.get("model") if isinstance(payload, dict) else None
        if model != self.model_id:
            raise ValueError(f"embedding is from {model}, not {self.model_id}")
        feats = payload.get("vision_feats")
        if self._layout is None:
            raise ValueError("no frame encoded yet to check the embedding against")
        if not (
            isinstance(feats, list)
            and all(isinstance(f, torch.Tensor) for f in feats)
            and layout(feats) == self._layout
        ):
            raise ValueError("embedding's features aren't shaped like the encoder's")
        return feats

    def track(
        self,
        frames: Iterable[tuple[Frame, Embedding | None]],
        prompt: Prompt,
        remember: bool = True,
    ) -> Iterator[Mask | None]:
        """Yield the object's mask on each frame.

        The prompt is on the first frame. Frames with an embedding skip the
        image encoder. Without remember, masks aren't encoded into the memory
        later frames are tracked from, which halves the time of a single
        frame.
        """
        session = self.processor.init_video_session(
            inference_device=self.device, dtype=torch.float16
        )
        for i, (frame, embedding) in enumerate(frames):
            inputs = self.processor(images=frame, device=self.device, return_tensors="pt")
            size = frame.shape[:2]
            if i == 0:
                self._add_prompt(session, prompt, size)
            if embedding is not None and self._position_embeddings is not None:
                # The model reads the cache before running its image encoder.
                session.cache.cache_vision_features(
                    i,
                    {"vision_feats": embedding, "vision_pos_embeds": self._position_embeddings},
                )
            with torch.inference_mode():
                out = self.model(
                    inference_session=session,
                    frame=inputs.pixel_values[0].to(torch.float16),
                    run_mem_encoder=remember,
                )
            self._forget(session, i)
            masks = self.processor.post_process_masks([out.pred_masks], original_sizes=[size])[0]
            yield masks[0, 0].cpu().numpy()

    def segment(
        self, frame: Frame, prompts: Sequence[Prompt], embedding: Embedding | None = None
    ) -> list[Mask | None]:
        """The mask of the object each prompt points at, encoding the frame at most once."""
        if embedding is None:
            embedding = self.features(frame)
        return [next(self.track([(frame, embedding)], p, remember=False)) for p in prompts]

    def find_similar(self, frame: Frame, box: Box) -> list[Box]:
        """Return every object on the frame like the one in box, most confident first."""
        if not self.supports_exemplars:
            raise ValueError(f"{self.model_id} cannot search by exemplar")
        if self._detector is None:
            # Loaded on first use so a worker that never gets an exemplar
            # task keeps the card's memory for tracking.
            detector = Sam3Model.from_pretrained(
                self.model_id, dtype=torch.float16, attn_implementation=self._attn
            )
            self._detector = detector.to(self.device).eval()
            self._detector_processor = Sam3Processor.from_pretrained(self.model_id)
        h, w = frame.shape[:2]
        x, y, bw, bh = box
        inputs = self._detector_processor(
            images=frame,
            input_boxes=[[[x * w, y * h, (x + bw) * w, (y + bh) * h]]],
            input_boxes_labels=[[1]],
            return_tensors="pt",
        ).to(self.device)
        with torch.inference_mode():
            out = self._detector(
                pixel_values=inputs.pixel_values.to(torch.float16),
                input_ids=inputs.input_ids,
                attention_mask=inputs.attention_mask,
                input_boxes=inputs.input_boxes.to(torch.float16),
                input_boxes_labels=inputs.input_boxes_labels,
            )
        found = self._detector_processor.post_process_object_detection(
            out, threshold=EXEMPLAR_THRESHOLD, target_sizes=[(h, w)]
        )[0]
        scores = found["scores"].float().cpu().numpy()
        boxes = found["boxes"].float().cpu().numpy()
        out_boxes: list[Box] = []
        for i in np.argsort(-scores):
            x0, y0, x1, y1 = (float(v) for v in boxes[i])
            out_boxes.append((x0 / w, y0 / h, (x1 - x0) / w, (y1 - y0) / h))
        return out_boxes

    def _forget(self, session: Any, frame_idx: int) -> None:
        """Drop state the model no longer reads so memory stays flat on long clips.

        The session keeps every streamed frame and every frame's memory, but
        tracking only looks back memory_frames frames plus the prompt frame.
        Frames are set to None rather than removed because the session numbers
        new frames by how many it holds.
        """
        session.processed_frames[frame_idx] = None
        for outputs in session.output_dict_per_obj.values():
            outputs["non_cond_frame_outputs"].pop(frame_idx - self.memory_frames, None)

    def _add_prompt(self, session: Any, prompt: Prompt, size: tuple[int, int]) -> None:
        h, w = size
        if isinstance(prompt, PointPrompt):
            inputs = {
                "input_points": [[[[prompt.x * w, prompt.y * h]]]],
                "input_labels": [[[1]]],
            }
        else:
            x, y, bw, bh = prompt.box
            inputs = {"input_boxes": [[[x * w, y * h, (x + bw) * w, (y + bh) * h]]]}
        self.processor.add_inputs_to_inference_session(
            inference_session=session, frame_idx=0, obj_ids=1, original_size=size, **inputs
        )
