# krill worker

Python GPU worker. Runs SAM 3 / SAM 2.1, YOLO, and classic CV pre-labelers.

```sh
uv sync            # base + dev deps (no torch)
uv run pytest
uv run ruff check . && uv run ruff format --check . && uv run mypy src
```

Torch is provided by the Docker base image (ROCm 6.4.1 for the RX 6600, CUDA for NVIDIA).
For local GPU work on Linux, install the matching torch wheel yourself, then `uv sync --extra ml`.

Depth for stereo recordings comes from `depth.py` (OpenCV SGBM) or, with `KRILL_DEPTH_MATCHER=neural`,
from `neural_depth.py`: Lite Any Stereo V2 for the match and Depth Anything V2 Small as a guide for
`depth_refine.py`, which makes the depth steps hard and cleans up around them. The stereo network's
code isn't packaged, so it's kept under `src/krill_worker/vendor/` with its licence; the tests that
load the networks are skipped without torch, timm and transformers.
