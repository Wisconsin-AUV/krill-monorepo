#!/usr/bin/env bash
# Score keypoint tracking on the ZED tracks in zed.json, as the tracking
# check does. See zed.py.
#
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh --only sos-roll --turn 20
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh --gyro
#
# FRAMES holds the tracks' frames laid out as the bucket is
# (videos/<id>/frames/<idx>.jpg, and right/, depth/, depth-mask/ and depth.json
# for --stereo), and CACHE (default ~/.cache/krill-zed)
# SAM's masks, so runs after the first don't need the GPU and match. Models
# load from the krill-hf volume. LABELS, zed.sql's output, scores the boxes
# posed in the database instead of zed.json's; add --write /cache/zed.json to
# keep them. DEPTH, the tracks' depth laid out as the bucket is
# (videos/<id>/depth/<idx>.png and depth-mask/<idx>.png), splits the boxes by
# whether depth finds SAM's mask spilled onto something far behind the
# object; add --trim to track on the trimmed masks.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
project=${KRILL_PROJECT:-krill-server}
frames=$(cd "${FRAMES:?set FRAMES to the directory holding the frames}" && pwd)
cache=${CACHE:-$HOME/.cache/krill-zed}
image=${KRILL_WORKER_IMAGE:-$(docker inspect --format '{{.Config.Image}}' "$project-worker-1")}
mkdir -p "$cache"

mounts=()
if [ -n "${LABELS:-}" ]; then
    dir=$(cd "$(dirname "$LABELS")" && pwd)
    mounts+=(-v "$dir:/labels:ro")
    set -- --labels "/labels/$(basename "$LABELS")" "$@"
fi

if [ -n "${DEPTH:-}" ]; then
    mounts+=(-v "$(cd "$DEPTH" && pwd):/depth:ro")
    set -- --depth /depth "$@"
fi

docker run --rm \
    --device /dev/kfd --device /dev/dri -e HSA_OVERRIDE_GFX_VERSION=10.3.0 \
    -e PYTHONPATH=/src:/gen -e HF_HUB_OFFLINE=1 \
    -v "$repo/worker/src:/src:ro" -v "$repo/worker/gen:/gen:ro" \
    -v "$here:/kp:ro" -v "$frames:/frames:ro" -v "$cache:/cache" \
    "${mounts[@]}" -v krill-hf:/root/.cache/huggingface \
    --entrypoint sh "$image" -c \
    'python /kp/zed.py --tracks /kp/zed.json --frames /frames --cache /cache "$@"; s=$?; chown -R '"$(id -u):$(id -g)"' /cache; exit $s' \
    sh "$@"
