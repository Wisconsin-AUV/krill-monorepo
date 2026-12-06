"""Measure smaller ways to store a frame's SAM embedding, and what each changes.

An embedding is the three feature levels SamTracker.features returns, saved
with torch.save as fp16. Each option here encodes the stored levels some other
way, and decodes them back for tracking:

    sizes   every option on every frame (or every Nth) of the clips in
            clips.json: bytes per level, encode and decode time on one CPU
            thread, whether the round trip is bit-exact, and the error it
            adds to each level
    agree   one clip on the GPU, in one process: each track in clips.json
            followed with the stored embeddings, then with each option's
            round-tripped ones, then with the stored ones again, which is
            the noise floor. Every frame is also segmented on its own from
            the box the first stored run tracked there.
    report  markdown tables and a figure from the JSON the other two wrote

Options that "recompute" the high-res levels store only the image embedding
and run the encoder's first two stages on the frame when tracking, since the
two high-res levels are lateral projections of those stages alone.

Run through shrink.sh, which copies the clips from the server's MinIO and
starts the worker image.
"""

import argparse
import io
import json
import statistics
import time
from collections.abc import Callable, Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import numpy as np
import torch
import zstandard
from torch.nn import functional

from krill_worker.frames import decode_frame
from krill_worker.sam import SamTracker
from krill_worker.track import Box, BoxPrompt, Mask, mask_box

LEVELS = ("high-res 0", "high-res 1", "image_embed")

Array = np.ndarray[Any, Any]


def shuffle(a: Array) -> bytes:
    """The fp16 values' high bytes, then their low bytes, which zstd packs better."""
    return np.ascontiguousarray(a.view(np.uint8).reshape(-1, 2).T).tobytes()


def unshuffle(data: bytes, shape: tuple[int, ...]) -> Array:
    planes = np.frombuffer(data, np.uint8).reshape(2, -1)
    return np.ascontiguousarray(planes.T).view(np.float16).reshape(shape)


def channels(a: Array) -> Array:
    return a.reshape(-1, a.shape[-1]).astype(np.float32)


def quantize(a: Array, bits: int) -> bytes:
    """Per channel, min to max in 2^bits steps; offsets and steps kept as fp32."""
    c = channels(a)
    lo, hi = c.min(0), c.max(0)
    top = (1 << bits) - 1
    step = np.where(hi > lo, (hi - lo) / top, 1).astype(np.float32)
    q = np.rint((c - lo) / step).clip(0, top).astype(np.uint8)
    if bits == 4:
        q = q.reshape(-1)
        q = q[0::2] | (q[1::2] << 4)
    return lo.astype(np.float32).tobytes() + step.tobytes() + q.tobytes()


def dequantize(data: bytes, shape: tuple[int, ...], bits: int) -> Array:
    n = shape[-1]
    lo = np.frombuffer(data, np.float32, n)
    step = np.frombuffer(data, np.float32, n, 4 * n)
    q = np.frombuffer(data, np.uint8, offset=8 * n)
    if bits == 4:
        q = np.stack([q & 15, q >> 4], 1).reshape(-1)
    c = q.reshape(-1, n).astype(np.float32) * step + lo
    return c.astype(np.float16).reshape(shape)


def side(shape: tuple[int, ...]) -> int:
    return round(shape[0] ** 0.5)


def halve(a: Array) -> Array:
    s = side(a.shape)
    g = a.reshape(s // 2, 2, s // 2, 2, -1).astype(np.float32).mean((1, 3))
    return g.astype(np.float16)


def double(small: Array, shape: tuple[int, ...]) -> Array:
    s = side(shape)
    t = torch.from_numpy(small.astype(np.float32)).permute(2, 0, 1)[None]
    up = functional.interpolate(t, size=(s, s), mode="bilinear", align_corners=False)
    return up[0].permute(1, 2, 0).numpy().astype(np.float16).reshape(shape)


# How one level is written: fp16, bf16, int8, int4, half (fp16 at half
# resolution, upsampled when read), or drop (recomputed from the frame).
LevelCodec = str


@dataclass(frozen=True)
class Option:
    name: str
    levels: tuple[LevelCodec, LevelCodec, LevelCodec]
    zstd: int | None = None
    # Whether 16-bit values are written as two byte planes.
    shuffle: bool = True

    @property
    def lossless(self) -> bool:
        return all(c == "fp16" for c in self.levels)

    def encode_level(self, codec: LevelCodec, a: Array) -> bytes:
        if codec == "drop":
            return b""
        if codec == "fp16":
            raw = shuffle(a) if self.shuffle else a.tobytes()
        elif codec == "bf16":
            raw = shuffle(torch.from_numpy(a).to(torch.bfloat16).view(torch.int16).numpy())
        elif codec == "half":
            raw = shuffle(halve(a))
        else:
            raw = quantize(a, 8 if codec == "int8" else 4)
        return zstandard.ZstdCompressor(level=self.zstd).compress(raw) if self.zstd else raw

    def decode_level(self, codec: LevelCodec, data: bytes, shape: tuple[int, ...]) -> Array | None:
        if codec == "drop":
            return None
        raw = zstandard.ZstdDecompressor().decompress(data) if self.zstd else data
        if codec == "fp16":
            if self.shuffle:
                return unshuffle(raw, shape)
            return np.frombuffer(raw, np.float16).reshape(shape).copy()
        if codec == "bf16":
            bf = torch.from_numpy(unshuffle(raw, shape).view(np.int16).copy()).view(torch.bfloat16)
            return bf.to(torch.float16).numpy()
        if codec == "half":
            s = side(shape) // 2
            return double(unshuffle(raw, (s, s, shape[-1])), shape)
        return dequantize(raw, shape, 8 if codec == "int8" else 4)

    def encode(self, feats: list[Array]) -> list[bytes]:
        return [self.encode_level(c, a) for c, a in zip(self.levels, feats, strict=True)]

    def decode(self, parts: list[bytes], shapes: list[tuple[int, ...]]) -> list[Array | None]:
        return [
            self.decode_level(c, p, s) for c, p, s in zip(self.levels, parts, shapes, strict=True)
        ]


FP16 = ("fp16", "fp16", "fp16")
OPTIONS = [
    *(Option(f"zstd-{z}", FP16, z, shuffle=False) for z in (1, 3, 9, 19)),
    *(Option(f"shuffle zstd-{z}", FP16, z) for z in (1, 3, 9, 19)),
    Option("bf16 zstd-3", ("bf16", "bf16", "bf16"), 3),
    Option("int8", ("int8", "int8", "int8")),
    Option("int8 zstd-3", ("int8", "int8", "int8"), 3),
    Option("int8 high-res zstd-3", ("int8", "int8", "fp16"), 3),
    Option("int8 image_embed zstd-3", ("fp16", "fp16", "int8"), 3),
    Option("int4 high-res, int8 image_embed zstd-3", ("int4", "int4", "int8"), 3),
    Option("half-res level 0 zstd-3", ("half", "fp16", "fp16"), 3),
    Option("recompute level 0 zstd-3", ("drop", "fp16", "fp16"), 3),
    Option("recompute high-res zstd-3", ("drop", "drop", "fp16"), 3),
    Option("recompute high-res, bf16 image_embed zstd-3", ("drop", "drop", "bf16"), 3),
    Option("recompute high-res, int8 image_embed zstd-3", ("drop", "drop", "int8"), 3),
]
BY_NAME = {o.name: o for o in OPTIONS}
# Lossless options give bit-identical features, which sizes checks on every
# frame, so only one of them is tracked. int8 without zstd reads back the
# same values as with it.
TRACKED = [
    o for o in OPTIONS if (not o.lossless and o.name != "int8") or o.name == "shuffle zstd-3"
]


def key(video: int, kind: str, idx: int) -> str:
    ext = "jpg" if kind == "frames" else "pt"
    return f"videos/{video}/{kind}/{idx:06d}.{ext}"


def load_stored(data: Path, video: int, idx: int) -> tuple[bytes, list[torch.Tensor]]:
    raw = (data / key(video, "embeddings", idx)).read_bytes()
    payload = torch.load(io.BytesIO(raw), map_location="cpu", weights_only=True)
    return raw, list(payload["vision_feats"])


def rel_rms(a: Array, b: Array) -> float:
    a32, b32 = a.astype(np.float32), b.astype(np.float32)
    return float(np.sqrt(((a32 - b32) ** 2).mean() / (b32**2).mean()))


def timed(fn: Callable[[], Any]) -> tuple[Any, float]:
    start = time.perf_counter()
    out = fn()
    return out, (time.perf_counter() - start) * 1000


def sizes(args: argparse.Namespace) -> None:
    torch.set_num_threads(1)
    spec = json.loads(args.clips.read_text())
    groups = {**spec["clips"], **spec["sizes"]}
    out: dict[str, Any] = {"levels": LEVELS, "frames": {}, "options": {}}
    rows: dict[str, dict[str, list[Any]]] = {}

    def add(name: str, field: str, value: Any) -> None:
        rows.setdefault(name, {}).setdefault(field, []).append(value)

    for group, g in groups.items():
        start, end = g["frames"]
        idxs = list(range(start, end, args.every))
        out["frames"][group] = len(idxs)
        for idx in idxs:
            raw, tensors = load_stored(args.data, g["video"], idx)
            feats = [t.numpy() for t in tensors]
            shapes = [f.shape for f in feats]
            add("stored", "group", group)
            add("stored", "bytes", len(raw))
            add("stored", "level_bytes", [f.nbytes for f in feats])

            def save(ts: list[torch.Tensor] = tensors) -> bytes:
                buf = io.BytesIO()
                torch.save({"model": spec["model"], "vision_feats": ts}, buf)
                return buf.getvalue()

            saved, ms = timed(save)
            add("stored", "encode_ms", ms)
            _, ms = timed(lambda s=saved: torch.load(io.BytesIO(s), weights_only=True))
            add("stored", "decode_ms", ms)
            for opt in OPTIONS:
                parts, enc_ms = timed(lambda o=opt, f=feats: o.encode(f))
                decoded, dec_ms = timed(
                    lambda o=opt, p=parts, s=shapes: [
                        None if a is None else torch.from_numpy(a) for a in o.decode(p, s)
                    ]
                )
                add(opt.name, "group", group)
                add(opt.name, "bytes", sum(len(p) for p in parts))
                add(opt.name, "level_bytes", [len(p) for p in parts])
                add(opt.name, "encode_ms", enc_ms)
                add(opt.name, "decode_ms", dec_ms)
                exact = all(
                    d is None or torch.equal(d, t) for d, t in zip(decoded, tensors, strict=True)
                )
                add(opt.name, "exact", exact)
                add(
                    opt.name,
                    "rel_rms",
                    [
                        None if d is None else rel_rms(d.numpy(), f)
                        for d, f in zip(decoded, feats, strict=True)
                    ],
                )
            print(f"{group} {idx}", flush=True)
    out["options"] = rows
    args.out.write_text(json.dumps(out))


def high_res(tracker: SamTracker, frame: Any, levels: int = 2) -> list[torch.Tensor]:
    """The first levels, from only the encoder stages they are projected from.

    The neck adds no coarser level into levels 0 and 1 (fpn_top_down_levels),
    so level n depends on the patch embedding and stages 0 to n alone.
    """
    model: Any = tracker.model
    inputs = tracker.processor(images=frame, device=tracker.device, return_tensors="pt")
    pixels = inputs.pixel_values.to(torch.float16)
    backbone = model.vision_encoder.backbone
    neck = model.vision_encoder.neck
    with torch.inference_mode():
        h = backbone.patch_embed(pixels)
        h = h + backbone._get_pos_embed(h.shape[1:3])
        stages = []
        for i, block in enumerate(backbone.blocks[: backbone.stage_ends[levels - 1] + 1]):
            h = block(h)
            if i in backbone.stage_ends:
                stages.append(h)
        n = len(neck.convs) - 1
        lateral = [neck.convs[n - i](s.permute(0, 3, 1, 2)) for i, s in enumerate(stages)]
        project = [model.mask_decoder.conv_s0, model.mask_decoder.conv_s1]
        feats = [p(x) for p, x in zip(project, lateral, strict=False)]
    return [
        f.flatten(2).permute(2, 0, 1).to("cpu").clone(memory_format=torch.contiguous_format)
        for f in feats
    ]


def sync() -> None:
    if torch.cuda.is_available():
        torch.cuda.synchronize()


def iou(a: Mask | None, b: Mask | None) -> float:
    a_any = a is not None and bool(a.any())
    b_any = b is not None and bool(b.any())
    if not (a_any or b_any):
        return 1.0
    if not (a_any and b_any):
        return 0.0
    return float(np.logical_and(a, b).sum() / np.logical_or(a, b).sum())


def shift(a: Box | None, b: Box | None, w: int, h: int) -> float | None:
    """The largest move of any box edge, in pixels of the working frame."""
    if a is None or b is None:
        return None
    ax, ay, aw, ah = a
    bx, by, bw, bh = b
    return max(
        abs(ax - bx) * w,
        abs(ay - by) * h,
        abs(ax + aw - bx - bw) * w,
        abs(ay + ah - by - bh) * h,
    )


class Scores:
    def __init__(self) -> None:
        self.rows: list[dict[str, Any]] = []

    def add(
        self, item: str, frame: int, ref: Mask | None, got: Mask | None, w: int, h: int
    ) -> None:
        a = None if ref is None else mask_box(ref)
        b = None if got is None else mask_box(got)
        self.rows.append(
            {
                "item": item,
                "frame": frame,
                "iou": iou(ref, got),
                "shift": shift(a, b, w, h),
                "present": [a is not None, b is not None],
                "identical": (ref is None and got is None)
                or (ref is not None and got is not None and np.array_equal(ref, got)),
            }
        )

    def summary(self) -> dict[str, Any]:
        seen = [r for r in self.rows if any(r["present"])]
        ious = [r["iou"] for r in seen] or [1.0]
        shifts = [r["shift"] for r in seen if r["shift"] is not None] or [0.0]
        worst = min(seen, key=lambda r: r["iou"]) if seen else None
        return {
            "frames": len(seen),
            "iou_mean": statistics.fmean(ious),
            "iou_min": min(ious),
            "worst": None if worst is None else f"{worst['item']}@{worst['frame']}",
            "shift_mean": statistics.fmean(shifts),
            "shift_max": max(shifts),
            "presence_differs": sum(1 for r in seen if r["present"][0] != r["present"][1]),
            "identical": sum(1 for r in self.rows if r["identical"]),
            "compared": len(self.rows),
        }


def agree(args: argparse.Namespace) -> None:
    spec = json.loads(args.clips.read_text())
    clip = spec["clips"][args.clip]
    video = clip["video"]
    start, end = clip["frames"]
    idxs = list(range(start, end))
    tracker = SamTracker(args.model or spec["model"])
    tracker.warm_up()

    frames = [decode_frame((args.data / key(video, "frames", i)).read_bytes()) for i in idxs]
    stored = [load_stored(args.data, video, i)[1] for i in idxs]
    shapes = [tuple(t.shape) for t in stored[0]]
    fh, fw = frames[0].shape[:2]
    result: dict[str, Any] = {"clip": args.clip, "frames": len(idxs), "size": [fw, fh], "runs": {}}

    # The recomputed levels against a full encode in this process and against
    # the stored ones, and what each costs on the GPU.
    full_ms, part_ms, first_ms, exact, diff = [], [], [], 0, [0.0, 0.0]
    for i in range(0, len(idxs), max(1, len(idxs) // 20)):
        sync()
        full, ms = timed(lambda f=frames[i]: (tracker.features(f), sync())[0])
        full_ms.append(ms)
        part, ms = timed(lambda f=frames[i]: (high_res(tracker, f), sync())[0])
        part_ms.append(ms)
        _, ms = timed(lambda f=frames[i]: (high_res(tracker, f, 1), sync())[0])
        first_ms.append(ms)
        exact += all(torch.equal(p, f) for p, f in zip(part, full[:2], strict=True))
        for lvl in range(2):
            d = (part[lvl].float() - stored[i][lvl].float()).abs().max().item()
            diff[lvl] = max(diff[lvl], d)
    result["recompute"] = {
        "checked": len(full_ms),
        "identical_to_full_encode": exact,
        "max_abs_diff_vs_stored": diff,
        "full_encode_ms": statistics.median(full_ms),
        "high_res_ms": statistics.median(part_ms),
        "level_0_ms": statistics.median(first_ms),
    }
    print("recompute", result["recompute"], flush=True)

    def embeddings(name: str) -> Callable[[int], list[torch.Tensor] | None]:
        if name.startswith("stored"):
            return lambda i: stored[i]
        if name == "encode":
            return lambda i: None
        opt = BY_NAME[name]
        cache: dict[int, list[bytes]] = {}

        def load(i: int) -> list[torch.Tensor]:
            if i not in cache:
                cache[i] = opt.encode([t.numpy() for t in stored[i]])
            levels = opt.decode(cache[i], shapes)
            if any(a is None for a in levels):
                hr = high_res(tracker, frames[i], sum(a is None for a in levels))
                return [hr[n] if a is None else torch.from_numpy(a) for n, a in enumerate(levels)]
            return [torch.from_numpy(a) for a in levels if a is not None]

        return load

    reference: dict[tuple[str, int], Mask | None] = {}
    prompts: dict[int, list[tuple[str, Box]]] = {}
    names = ["stored", *(o.name for o in TRACKED), "encode", "stored again"]
    if args.only:
        names = ["stored", *args.only, "stored again"]
    for name in names:
        emb = embeddings(name)
        track_scores, seg_scores = Scores(), Scores()
        tracked_frames = 0
        start_t = time.perf_counter()
        for item, t in clip["tracks"].items():
            first = idxs.index(t["frame"])

            def feed(
                first: int = first, emb: Callable[[int], list[torch.Tensor] | None] = emb
            ) -> Iterator[tuple[Any, list[torch.Tensor] | None]]:
                for i in range(first, len(idxs)):
                    yield frames[i], emb(i)

            for i, mask in enumerate(tracker.track(feed(), BoxPrompt(tuple(t["box"]))), first):
                got = None if mask is None else np.asarray(mask > 0)
                tracked_frames += 1
                if name == "stored":
                    reference[(item, i)] = got
                    box = None if got is None else mask_box(got)
                    if box is not None:
                        prompts.setdefault(i, []).append((item, box))
                else:
                    track_scores.add(item, idxs[i], reference[(item, i)], got, fw, fh)
        sync()
        track_ms = (time.perf_counter() - start_t) * 1000 / tracked_frames
        for i, on_frame in sorted(prompts.items()):
            masks = tracker.segment(frames[i], [BoxPrompt(b) for _, b in on_frame], emb(i))
            for (item, _), mask in zip(on_frame, masks, strict=True):
                got = None if mask is None else np.asarray(mask > 0)
                if name == "stored":
                    reference[("segment " + item, i)] = got
                else:
                    seg_scores.add(item, idxs[i], reference[("segment " + item, i)], got, fw, fh)
        if name == "stored":
            print(f"stored: {tracked_frames} tracked frames, {track_ms:.0f} ms each", flush=True)
            continue
        run = {
            "track_ms": track_ms,
            "track": track_scores.summary(),
            "segment": seg_scores.summary(),
            "track_rows": track_scores.rows,
            "segment_rows": seg_scores.rows,
        }
        result["runs"][name] = run
        print(
            f"{name}: track {json.dumps(run['track'])} segment {json.dumps(run['segment'])} "
            f"{track_ms:.0f} ms/frame",
            flush=True,
        )
    args.out.write_text(json.dumps(result))


def mib(n: float) -> str:
    return f"{n / 2**20:.2f}"


def report(args: argparse.Namespace) -> None:
    size = json.loads((args.results / "sizes.json").read_text())
    clips: dict[str, Any] = {}
    for path in sorted(args.results.glob("agree-*.json")):
        res = json.loads(path.read_text())
        clip = clips.setdefault(res["clip"], {**res, "runs": {}})
        clip["runs"].update(res["runs"])
    opts = size["options"]
    stored_bytes = statistics.fmean(opts["stored"]["bytes"])
    print(
        "| Option | MiB/frame | vs stored | per level (MiB) | encode ms | decode ms | exact "
        "| rel. RMS error per level |"
    )
    print("|---|---|---|---|---|---|---|---|")
    for name, r in opts.items():
        b = statistics.fmean(r["bytes"])
        levels = np.mean(np.array(r["level_bytes"], dtype=float), 0)
        errs = r.get("rel_rms")
        err = "-"
        if errs is not None:
            cols = list(zip(*errs, strict=True))
            err = " / ".join("recomputed" if None in c else f"{max(c):.4f}" for c in cols)
        exact = r.get("exact")
        print(
            f"| {name} | {mib(b)} | {b / stored_bytes:.1%} | "
            f"{' / '.join(mib(x) for x in levels)} | {statistics.median(r['encode_ms']):.0f} | "
            f"{statistics.median(r['decode_ms']):.0f} | "
            f"{'yes' if exact is None or all(exact) else 'no'} | {err} |"
        )
    print()
    print(
        "| Option | clip | track IoU mean | track IoU min | track shift mean / max px "
        "| segment IoU mean | segment IoU min | segment shift mean / max px "
        "| presence differs | track ms/frame |"
    )
    print("|---|---|---|---|---|---|---|---|---|---|")
    names = [o.name for o in TRACKED] + ["encode", "stored again"]
    for name in names:
        for clip, res in clips.items():
            run = res["runs"].get(name)
            if run is None:
                continue
            t, s = run["track"], run["segment"]
            print(
                f"| {name} | {clip} | {t['iou_mean']:.4f} | {t['iou_min']:.3f} ({t['worst']}) | "
                f"{t['shift_mean']:.2f} / {t['shift_max']:.0f} | {s['iou_mean']:.4f} | "
                f"{s['iou_min']:.3f} ({s['worst']}) | "
                f"{s['shift_mean']:.2f} / {s['shift_max']:.0f} | "
                f"{t['presence_differs']} + {s['presence_differs']} | {run['track_ms']:.0f} |"
            )
    print()
    for clip, res in clips.items():
        print(clip, json.dumps(res["recompute"]))
    if args.figure:
        figure(size, clips, args.figure)


def figure(size: dict[str, Any], clips: dict[str, Any], path: Path) -> None:
    """Size per frame beside the worst tracked and segmented mask of each clip."""
    import matplotlib

    matplotlib.use("Agg")
    import matplotlib.pyplot as plt

    names = [o.name for o in TRACKED] + ["encode", "stored again"]
    fixed = {"encode": [0], "stored again": size["options"]["stored"]["bytes"]}
    mib_per_frame = [
        statistics.fmean(fixed.get(n) or size["options"][n]["bytes"]) / 2**20 for n in names
    ]
    colors = ["#257de0", "#f47230", "#00b894"]
    ink, muted, grid = "#191919", "#666666", "#e5e5e5"
    fig, axes = plt.subplots(
        1,
        3,
        figsize=(13, 0.42 * len(names) + 1.6),
        sharey=True,
        gridspec_kw={"width_ratios": [1.2, 1, 1]},
    )
    y = np.arange(len(names))
    ax = axes[0]
    ax.barh(y, mib_per_frame, height=0.6, color=colors[0])
    for yi, v in zip(y, mib_per_frame, strict=True):
        label = f"{v:.2f}" if v else "none stored, frame encoded"
        ax.text(v + 0.1, yi, label, va="center", fontsize=8, color=ink)
    ax.set_xlim(0, 9)
    ax.set_title("MiB per frame (stored: 8.00)", fontsize=10, color=ink, loc="left")
    for ax, kind in ((axes[1], "track"), (axes[2], "segment")):
        for c, (clip, res) in enumerate(clips.items()):
            mins = [res["runs"][n][kind]["iou_min"] if n in res["runs"] else np.nan for n in names]
            ax.scatter(
                mins,
                y + (c - 1) * 0.2,
                s=28,
                color=colors[c],
                label=clip,
                zorder=3,
                edgecolors="white",
                linewidths=1,
            )
        ax.set_xlim(0.5, 1.01)
        ax.set_title(f"Worst {kind} mask IoU vs stored", fontsize=10, color=ink, loc="left")
    axes[2].legend(loc="lower left", fontsize=8, frameon=False)
    axes[0].set_yticks(y, names, fontsize=8, color=ink)
    axes[0].invert_yaxis()
    for ax in axes:
        ax.grid(axis="x", color=grid, linewidth=0.8)
        ax.set_axisbelow(True)
        for s in ("top", "right", "left"):
            ax.spines[s].set_visible(False)
        ax.spines["bottom"].set_color(muted)
        ax.tick_params(colors=muted, labelsize=8, length=0)
    fig.tight_layout()
    fig.savefig(path, dpi=150)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--clips", type=Path, default=Path(__file__).with_name("clips.json"))
    parser.add_argument("--data", type=Path, default=Path("/data"))
    sub = parser.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("sizes")
    p.add_argument("--every", type=int, default=1)
    p.add_argument("--out", type=Path, required=True)
    p = sub.add_parser("agree")
    p.add_argument("clip")
    p.add_argument("--model")
    p.add_argument("--only", nargs="*", help="track only these options")
    p.add_argument("--out", type=Path, required=True)
    p = sub.add_parser("report")
    p.add_argument("results", type=Path)
    p.add_argument("--figure", type=Path)
    args = parser.parse_args()
    {"sizes": sizes, "agree": agree, "report": report}[args.cmd](args)


if __name__ == "__main__":
    main()
