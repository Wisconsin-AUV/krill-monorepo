"""Depth from a rectified stereo pair with a learned matcher.

compute() gives what depth.compute does, from two networks instead of SGBM:

- Lite Any Stereo V2 (large, MIT) matches the pair, in one pass at NET_WIDTH.
- Depth Anything V2 Small (Apache-2.0) reads relative depth off the left image
  alone. depth_refine uses it to place the depth steps and smooth the
  surfaces; the depths themselves are the stereo match's.

It fills what SGBM leaves empty (plain walls, the pool floor far away) and has
no confidence to cut by, so open water and the surface get a depth too, right
or not. Both networks need torch, timm and transformers, which are imported
when a NeuralMatcher is made, and their weights come from the Hugging Face
hub the first time.
"""

import importlib
from typing import Any, Protocol

import cv2
import numpy as np
import numpy.typing as npt

from krill_worker import depth, depth_refine
from krill_worker.depth_refine import WORK_WIDTH

# The stereo network's input width. It works on a quarter of this and was
# trained on small disparities: at full size its output on pool frames is
# garbage, and 960 is blotchy. Narrower is faster and reads far, hazy water
# worse.
NET_WIDTH = 720
# The guide network's input height, a multiple of its 14-pixel patches. At
# 518 it places edges no better and takes four times as long.
GUIDE_HEIGHT = 294
GUIDE_PATCH = 14

STEREO_REPO = "tomtomtommi/LiteAnyStereoV2"
STEREO_FILE = "LAS2_L.pth"
STEREO_SIZE = "l"
GUIDE_MODEL = "depth-anything/Depth-Anything-V2-Small-hf"

# The stereo network's disparity bins, each four of its input pixels.
BINS = 48
# The network upsamples its quarter-size disparity with learned weights over
# each pixel's 3x3 neighbours, which blends the two sides of a depth step.
# Where the neighbours differ by this ratio and this many bins, the pixel
# takes the one neighbour with the largest weight instead.
STEP_RATIO = 1.4
STEP_BINS = 1.0

Image = npt.NDArray[np.uint8]
Map = npt.NDArray[np.float32]


class Matcher(Protocol):
    """Disparity for a rectified pair of BGR frames, in pixels of a
    WORK_WIDTH-wide image and at that size, with a guide map the same size
    that is larger where the scene is nearer."""

    def __call__(self, left: Image, right: Image) -> tuple[Map, Map]: ...


def work_size(width: int, height: int) -> tuple[int, int]:
    """The size refinement works at for frames of width x height."""
    return WORK_WIDTH, round(WORK_WIDTH * height / width)


def pick_device(torch: Any) -> str:
    if torch.cuda.is_available():
        return "cuda"
    if torch.backends.mps.is_available():
        return "mps"
    return "cpu"


class NeuralMatcher:
    """Both networks, loaded once and kept on the device."""

    model_id = f"{STEREO_REPO}/{STEREO_FILE}+{GUIDE_MODEL}"

    def __init__(self, device: str | None = None) -> None:
        import torch
        from huggingface_hub import hf_hub_download
        from transformers import AutoModelForDepthEstimation

        # The network's own code, untyped.
        las: Any = importlib.import_module("krill_worker.vendor.liteanystereo")
        self.torch = torch
        self.device = device or pick_device(torch)
        self.upsample = las.context_upsample

        stereo = las.LiteAnyStereoV2(model_size=STEREO_SIZE, fnet_pretrained=False)
        state = torch.load(
            hf_hub_download(STEREO_REPO, STEREO_FILE), map_location="cpu", weights_only=True
        )
        for key in ("model", "state_dict"):
            if key in state:
                state = state[key]
        state = {k.removeprefix("module."): v for k, v in state.items()}
        stereo.load_state_dict(state, strict=True)
        self.stereo = stereo.to(self.device).eval()

        self.guide = AutoModelForDepthEstimation.from_pretrained(GUIDE_MODEL).to(self.device).eval()
        self.mean = torch.tensor([0.485, 0.456, 0.406], device=self.device).view(1, 3, 1, 1)
        self.std = torch.tensor([0.229, 0.224, 0.225], device=self.device).view(1, 3, 1, 1)

    def __call__(self, left: Image, right: Image) -> tuple[Map, Map]:
        torch = self.torch
        with torch.no_grad():
            # RGB, 0..255, on the device at full size: resizing there costs a
            # fifth of what it does on the CPU.
            lt, rt = (
                torch.from_numpy(np.ascontiguousarray(x))
                .to(self.device)
                .permute(2, 0, 1)[None]
                .float()
                .flip(1)
                for x in (left, right)
            )
            size = work_size(left.shape[1], left.shape[0])
            return self._match(lt, rt, size), self._guide(lt, size)

    def _match(self, left: Any, right: Any, size: tuple[int, int]) -> Map:
        torch, net = self.torch, self.stereo
        f = torch.nn.functional
        width = NET_WIDTH
        height = round(width * left.shape[-2] / left.shape[-1])
        pad_h, pad_w = (-height) % 32, (-width) % 32
        pad = (pad_w // 2, pad_w - pad_w // 2, pad_h // 2, pad_h - pad_h // 2)
        a, b = (
            net.normalize_image(
                f.pad(
                    f.interpolate(
                        x, (height, width), mode="bilinear", align_corners=False, antialias=True
                    ),
                    pad,
                    mode="replicate",
                )
            )
            for x in (left, right)
        )
        feats_l, feats_r = net.fnet(a), net.fnet(b)
        prob = f.softmax(net.cost_agg(_correlation(feats_l[0], feats_r[0], BINS), feats_l), dim=1)
        bins = torch.arange(BINS, dtype=prob.dtype, device=prob.device).view(1, -1, 1, 1)
        low = torch.sum(prob * bins, 1, keepdim=True)

        weights = net.refine_3(net.refine_2(net.refine_1(feats_l[0]), net.stem_2(a)))
        weights = f.softmax(weights, 1)
        high, floor = f.max_pool2d(low, 3, 1, 1), -f.max_pool2d(-low, 3, 1, 1)
        step = (high > STEP_RATIO * floor.clamp(min=0.05)) & (high - floor > STEP_BINS)
        step = f.interpolate(step.float(), scale_factor=4, mode="nearest") > 0.5
        hard = f.one_hot(weights.argmax(1), 9).permute(0, 3, 1, 2).to(weights.dtype)
        full = self.upsample(low * 4.0, torch.where(step, hard, weights).float())

        full = full[:, :, pad[2] : pad[2] + height, pad[0] : pad[0] + width]
        out = f.interpolate(full, (size[1], size[0]), mode="bilinear", align_corners=False)
        return np.asarray((out * (size[0] / width))[0, 0].float().cpu().numpy(), np.float32)

    def _guide(self, left: Any, size: tuple[int, int]) -> Map:
        f = self.torch.nn.functional
        width = round(GUIDE_HEIGHT * left.shape[-1] / left.shape[-2] / GUIDE_PATCH) * GUIDE_PATCH
        x = f.interpolate(
            left, (GUIDE_HEIGHT, width), mode="bilinear", align_corners=False, antialias=True
        )
        y = self.guide(pixel_values=(x / 255.0 - self.mean) / self.std).predicted_depth
        y = f.interpolate(y[:, None], (size[1], size[0]), mode="bilinear", align_corners=True)
        return np.asarray(y[0, 0].float().cpu().numpy(), np.float32)


def _correlation(left: Any, right: Any, bins: int) -> Any:
    """The stereo network's correlation volume: each left feature against the
    right one `d` columns to its left, for every bin d. The network's own
    builds a five-dimensional product and takes five times as long for the
    same numbers."""
    out = left.new_zeros(left.shape[0], bins, left.shape[2], left.shape[3])
    for d in range(bins):
        out[:, d, :, d:] = (left[..., d:] * right[..., : left.shape[3] - d]).mean(1)
    return out


def compute(
    left: Image,
    right: Image,
    focal_length: float,
    baseline_m: float,
    settings: depth.Settings,
    matcher: Matcher,
    housing_left: Image | None = None,
    housing_right: Image | None = None,
    stabilizer: depth.Stabilizer | None = None,
    refinement: depth_refine.Refinement | None = None,
) -> tuple[depth.DepthMm, depth.Flags]:
    """Depth in millimetres and why each pixel is invalid, for a rectified
    pair of BGR frames, as depth.compute gives them.

    Of settings only scale and min_disparity apply. Nothing is flagged
    INVALID_LOW_CONFIDENCE. The far side of each depth step is flagged
    INVALID_EDGE, one pixel wide, and INVALID_STRIP covers the pixels whose
    match falls off the right eye's left edge rather than a fixed strip.
    """
    s = settings
    h, w = left.shape[:2]
    dw, dh = depth.size(w, h, s.scale)
    disparity, guide = matcher(left, right)
    disparity, edge = depth_refine.refine(disparity, guide, refinement)
    work_width = disparity.shape[1]
    if disparity.shape != (dh, dw):
        # Nearest, so a depth step stays a step.
        disparity = np.asarray(
            cv2.resize(disparity, (dw, dh), interpolation=cv2.INTER_NEAREST), np.float32
        )
        edge = cv2.resize(edge.astype(np.uint8), (dw, dh), interpolation=cv2.INTER_NEAREST) > 0
    # In frame pixels, as depth.compute has it.
    disparity = (disparity * np.float32(w / work_width)).astype(np.float32)

    flags = np.zeros((dh, dw), np.uint8)
    columns = (np.arange(dw, dtype=np.float32) + 0.5) / np.float32(s.scale)
    flags[disparity > columns[None, :]] |= depth.INVALID_STRIP
    flags[edge] |= depth.INVALID_EDGE
    small = cv2.resize(left, (dw, dh), interpolation=cv2.INTER_AREA)
    return depth.finish(
        disparity,
        flags,
        np.asarray(cv2.cvtColor(small, cv2.COLOR_BGR2GRAY), np.uint8),
        focal_length,
        baseline_m,
        s,
        housing_left,
        housing_right,
        stabilizer,
    )
