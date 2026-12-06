# Shrinking SAM embeddings

A frame's stored embedding is 8 MB, so a 1,000-frame clip takes 8 GB of MinIO's 100 GB. `shrink.py` measures smaller ways to store it, and how much each one changes the masks SAM tracks and segments from it.

```
scripts/embeddings/shrink.sh sizes --every 3 --out /out/sizes.json
GPU_LOCK=/path/to/gpu.lock scripts/embeddings/shrink.sh agree GX012131 --out /out/agree-GX012131.json
scripts/embeddings/shrink.sh report /out --figure /out/shrink.png
```

`shrink.sh` copies the frames and embeddings of the clips in `clips.json` from the server's MinIO into `CACHE` on first use (read only). It installs `zstandard`, which the worker image lacks, into the same place. Then it runs the worker image against `worker/src`. `agree` runs one clip on the GPU in one process. It tracks every track in `clips.json` from its hand-drawn box with the stored embeddings, then with each option's round-tripped embeddings, and then with the stored ones again. It also segments every frame on its own from the box the first stored run tracked there. Each run is compared with that first stored run.

## Recommendation

Store only `image_embed`, and recompute the two high-res levels from the frame on the GPU while tracking. With SAM 2.1 that gives:

- **2.0 MiB per frame as plain fp16 (4096 × 256 × 2 bytes), or 1.70 MiB with byte-shuffled zstd-3.** That is a quarter (21%) of the 8.0 MiB stored now, so a 1,000-frame clip takes 1.7 GB instead of 8 GB.
- **The same masks as encoding the frame live.** The recomputed levels are bit-identical to a full encode in the same process (72/72 frames checked). Where the stored embeddings match what this worker's encoder produces, masks were pixel-identical on every frame (GX012081, 169/169 tracked and 113/113 segmented frames).
- **A cost of 30 to 40 ms of GPU time per tracked frame,** against 92 to 105 ms for a full encode. Tracking with embeddings goes from about 95 to about 130 ms per frame. That still saves about 60% of the encoder's time, against 100% now.

Lossless compression alone saves only 8% (plain zstd) or 17% (byte-shuffled zstd). Every lossy option tried (bf16, int8, int4, half resolution) flips some masks when tracking. Single frames barely change, but tracking carries a small change forward through its memory. The worst cases were a track IoU of 0.78 for int8 and 0.94 for bf16.

## What a frame's embedding holds

`SamTracker.features` returns the three levels of SAM 2.1's image features. The worker saves them with `torch.save` as fp16 (`facebook/sam2.1-hiera-small`, the same for every clip measured).

| Level | Shape (tokens, batch, channels) | Grid | fp16 size | Share |
|---|---|---|---|---|
| high-res 0 | 65536 × 1 × 32 | 256 × 256 | 4.00 MiB | 50% |
| high-res 1 | 16384 × 1 × 64 | 128 × 128 | 2.00 MiB | 25% |
| image_embed | 4096 × 1 × 256 | 64 × 64 | 2.00 MiB | 25% |
| file | | | 8,390,228 B (8.00 MiB) | |

`torch.save` adds 1.6 KB. The position embeddings aren't stored, since the worker keeps them in memory.

The two high-res levels are only used in the mask decoder's upscaling, where they are added to the upsampled image embedding. `image_embed` feeds memory attention, the memory encoder and the mask decoder. In SAM 2.1's Hiera, high-res level 0 is a 1×1 projection of stage 1's output, and level 1 is one of stage 2's. The FPN neck adds no coarser level into either (`fpn_top_down_levels = [2, 3]`). Both levels can therefore be rebuilt from the frame by running only the patch embedding, the first 3 of the 16 blocks, two neck convolutions, and `conv_s0`/`conv_s1` (`high_res()` in `shrink.py`).

## Size per frame

Measured on 114 frames: every 3rd frame of the three tracked clips, plus 7 frames each of bins2 (image set) and DJI_0453 (drone footage). Encode and decode times are medians on one thread of the Ryzen 5 5600G, on a box shared with other jobs. Decode includes turning the bytes back into fp16 tensors.

| Option | MiB / frame | vs stored | per level (MiB) | encode ms | decode ms | rel. RMS error per level |
|---|---|---|---|---|---|---|
| stored (`torch.save`, fp16) | 8.00 | 100% | 4.00 / 2.00 / 2.00 | 4 | 1 | |
| zstd-1 | 7.32 | 91.5% | 3.65 / 1.84 / 1.84 | 8 | 7 | lossless |
| zstd-3 | 7.33 | 91.6% | 3.65 / 1.84 / 1.84 | 11 | 7 | lossless |
| zstd-9 | 7.32 | 91.5% | 3.65 / 1.84 / 1.84 | 16 | 7 | lossless |
| zstd-19 | 7.32 | 91.5% | 3.65 / 1.84 / 1.84 | 812 | 8 | lossless |
| shuffle zstd-1 | 6.73 | 84.2% | 3.33 / 1.70 / 1.70 | 11 | 20 | lossless |
| shuffle zstd-3 | 6.67 | 83.4% | 3.27 / 1.70 / 1.70 | 21 | 20 | lossless |
| shuffle zstd-9 | 6.62 | 82.7% | 3.22 / 1.70 / 1.70 | 49 | 20 | lossless |
| shuffle zstd-19 | 6.57 | 82.1% | 3.18 / 1.69 / 1.69 | 952 | 23 | lossless |
| bf16, shuffle zstd-3 | 5.37 | 67.0% | 2.55 / 1.40 / 1.42 | 29 | 23 | 0.18% / 0.17% / 0.17% |
| int8 per channel | 4.00 | 50.0% | 2.00 / 1.00 / 1.00 | 20 | 14 | 1.0% / 0.9% / 0.7% |
| int8 per channel, zstd-3 | 3.66 | 45.8% | 1.83 / 0.91 / 0.93 | 24 | 17 | 1.0% / 0.9% / 0.7% |
| int8 high-res only, zstd-3 | 4.43 | 55.4% | 1.83 / 0.91 / 1.70 | 22 | 19 | 1.0% / 0.9% / 0 |
| int8 image_embed only, zstd-3 | 5.90 | 73.7% | 3.27 / 1.70 / 0.93 | 24 | 19 | 0 / 0 / 0.7% |
| int4 high-res, int8 image_embed, zstd-3 | 1.91 | 23.8% | 0.59 / 0.39 / 0.93 | 29 | 18 | 17% / 16% / 0.7% |
| level 0 at half resolution, zstd-3 | 4.20 | 52.5% | 0.79 / 1.70 / 1.70 | 16 | 27 | 68% / 0 / 0 |
| recompute level 0, zstd-3 | 3.40 | 42.5% | – / 1.70 / 1.70 | 6 | 9 | recomputed |
| **recompute high-res, zstd-3** | **1.70** | **21.2%** | – / – / 1.70 | 3 | 5 | recomputed |
| recompute high-res, bf16 image_embed, zstd-3 | 1.42 | 17.7% | – / – / 1.42 | 8 | 6 | 0.17% |
| recompute high-res, int8 image_embed, zstd-3 | 0.93 | 11.6% | – / – / 0.93 | 5 | 4 | 0.7% |

- "shuffle" writes each level's high bytes, then its low bytes. zstd packs fp16 features far better that way, since the low bytes are close to random.
- The lossless options round-trip bit-exactly on every frame (checked). The error column is the RMS error relative to the level's RMS, and it is the worst over all frames.
- int8 and int4 map each channel's min to max onto 256 or 16 steps, with the offset and step kept as fp32.
- Half resolution averages 2×2 cells and upsamples bilinearly when read. Level 0 has too much fine detail for that (68% error).
- The ratios hardly differ between footage. Shuffle zstd-3 gives 6.56 to 6.73 MiB on GX012081, GX012078, DJI_0453, bins2 and GX012131. int8 zstd-3 gives 3.66 to 3.68 MiB.

## Mask agreement

Three clips of different footage, embedded on the server with sam2.1-hiera-small. Each was tracked from the hand-drawn first box of every human-labeled track, to the clip's end.

- **GX012078** (crates in the pool, 5312×2988 GoPro): clip 270, frames 0 to 74. bin_blood and bin_fire, 150 tracked frames, 80 of them with an object.
- **GX012081** (gate, GoPro): clip 295, frames 1200 to 1274. gate_sos from 1216, gate_pole and gate_hammer from 1220, 169 tracked frames, 113 with an object.
- **GX012131** (gate from farther away, 2704×1520): clip 171, frames 0 to 149. gate_hammer, gate_sos and both poles, 600 tracked frames, all with an object. The signs are 20 to 30 px wide, and the right pole is 16 px wide, at the 1024-pixel working size.

Each mask is compared with the first stored run in the same process. Over all three clips that is 793 tracked and 793 segmented masks with an object.

| Option | track IoU mean | track IoU min (GX012078 / 081 / 131) | tracked masks under 0.99 | max box shift px | tracked masks identical | segment IoU mean | segment IoU min (078 / 081 / 131) | segmented masks identical |
|---|---|---|---|---|---|---|---|---|
| stored again (noise floor) | 1.0000 | 1.000 / 1.000 / 1.000 | 0 | 0 | 100% | 1.0000 | 1.000 / 1.000 / 1.000 | 100% |
| encode live, no embedding | 0.9997 | 1.000 / 1.000 / 0.994 | 0 | 1 | 76% | 0.9998 | 1.000 / 1.000 / 0.995 | 79% |
| shuffle zstd-3 (lossless) | 1.0000 | 1.000 / 1.000 / 1.000 | 0 | 0 | 100% | 1.0000 | 1.000 / 1.000 / 1.000 | 100% |
| bf16 | 0.9991 | 0.983 / 0.982 / 0.941 | 14 | 11 | 64% | 0.9997 | 1.000 / 0.997 / 0.960 | 67% |
| int8 | 0.9974 | 0.989 / **0.776** / 0.865 | 32 | 20 | 40% | 0.9993 | 0.999 / 0.996 / 0.960 | 40% |
| int8 high-res only | 0.9992 | 0.999 / 0.941 / 0.908 | 6 | 11 | 61% | 0.9997 | 1.000 / 0.999 / 0.997 | 62% |
| int8 image_embed only | 0.9983 | 0.999 / 0.980 / 0.866 | 16 | 11 | 44% | 0.9994 | 0.999 / 0.996 / 0.960 | 43% |
| int4 high-res, int8 image_embed | 0.9952 | 0.989 / 0.925 / 0.896 | 57 | 101 | 15% | 0.9954 | 0.994 / 0.988 / 0.919 | 1% |
| level 0 at half resolution | 0.9818 | 0.972 / 0.907 / 0.861 | 521 | 125 | 14% | 0.9883 | 0.990 / 0.978 / 0.936 | 0% |
| recompute level 0 | 0.9993 | 1.000 / 1.000 / 0.908 | 5 | 7 | 82% | 1.0000 | 1.000 / 1.000 / 0.998 | 97% |
| **recompute high-res** | **0.9998** | **1.000 / 1.000 / 0.995** | **0** | **1** | **83%** | **0.9999** | **1.000 / 1.000 / 0.997** | **91%** |
| recompute high-res, bf16 image_embed | 0.9993 | 0.989 / 0.998 / 0.937 | 6 | 1 | 67% | 0.9997 | 1.000 / 0.998 / 0.961 | 68% |
| recompute high-res, int8 image_embed | 0.9978 | 0.989 / 0.980 / 0.865 | 36 | 11 | 42% | 0.9994 | 0.999 / 0.996 / 0.960 | 44% |

"Box shift" is the largest move of any box edge, in pixels at the 1024-pixel working size. Every option found the object on exactly the same frames as the stored run. Box-shift values of 101 and 125 px come from a stray patch the mask picked up away from the object. Per-clip tables, with the frame each worst case is on, come from `shrink.sh report`.

![Size per frame, and the worst tracked and segmented mask IoU of each clip, per option](shrink.png)

Reading the results:

- **Within one process, SAM was deterministic.** Running the stored embeddings again reproduced every mask on all three clips.
- **Tracking amplifies small changes; single frames don't.** bf16 changes each level by about 0.2%, and int8 by about 1%. Each frame segmented alone barely moves (IoU ≥ 0.96). A track can still flip between part of an object and all of it, and then stay flipped for a few frames. For int8 that was GX012081 gate_hammer at frame 1252 (IoU 0.78, box edge 20 px off), and GX012131 gate_sos at frame 107 (0.87).
- **Recomputing the high-res levels changes nothing that encoding live doesn't.** On GX012081 the stored embeddings equal this worker's encoder output exactly, and every mask was identical. On GX012078, level 1 differed by one fp16 step on some frames, and 122/150 tracked masks were identical (min IoU 0.9996, the same as encoding live).
- **GX012131's embeddings came from an older encoder.** It was embedded on 2026-10-14 by a worker older than v0.4.0, before the fp16 attention. That is the likely reason its stored levels differ from a fresh encode by up to 0.0045. On that clip, recomputing gives the same disagreement as encoding live (min 0.995 vs 0.994). Recomputing only level 0, which mixes a fresh level 0 with old levels 1 and 2, flipped the thin right pole (0.908).
- **Measured GPU time per frame** (median of 22 to 25 frames per clip, RX 6600, sharing the GPU with the production worker): full encode 92 to 105 ms; high-res levels 0 and 1 together 30 to 40 ms; level 0 alone 15 to 25 ms. Tracking ran at 93 to 108 ms per frame with stored embeddings, 132 to 136 with recomputed high-res levels, and 182 to 275 encoding every frame. The tracking times are rough, because the harness decodes in the main thread instead of in the worker's prefetch threads.

## Follow-up: what a change would look like

This is not shipped. It would need a follow-up issue:

1. `SamTracker.embed` saves `{"model": ..., "vision_feats": [image_embed]}`, which is 2.0 MiB as plain fp16 with `torch.save`. Byte-shuffled zstd-3 gets it to 1.7 MiB, but that needs the `zstandard` package added to the worker. SW-51's `load_embedding` check has to accept both the one-level layout and the old three-level layout, so existing files keep working until they are regenerated or deleted.
2. Where a loaded embedding meets a frame on the GPU, fill in the two high-res levels with `high_res()` from `shrink.py`. That means `feed()` in `run_track`, before `track` and `segmenter` see it. It runs the patch embedding, blocks 0 to 2, `neck.convs[3]`/`[2]` and `conv_s0`/`conv_s1` on the `pixel_values` the processor already makes for the frame. Do it on the main thread, not in the prefetch threads, since it uses the GPU.
3. Change the "about 8 MB" sizing used for storage estimates and the SW-56 cap to about 2 MB per frame.
4. This only works for SAM 2.1. SAM 3's neck builds every level from the last ViT layer (`Sam3VisionNeck` scales one hidden state), so recomputing a level there costs a full encode. SAM 3 is untested here because it is gated. For it, only lossless zstd (−17%) is free, and int8 (−54%) comes with the mask flips above.

If tracking speed matters more than space, recompute only level 0. That stores 3.4 MiB (zstd) or 4.0 MiB per frame and costs 15 to 25 ms per frame. Its masks matched exactly on the two clips whose embeddings this encoder reproduces.
