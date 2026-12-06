#!/usr/bin/env bash
# Score keypoint tracking on the ZED tracks in zed.json, as the tracking
# check does. See zed.py.
#
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh --only sos-roll --turn 20
#   FRAMES=~/zed-frames scripts/keypoints/zed.sh --gyro
#
# FRAMES holds the tracks' frames laid out as the bucket is
# (videos/<id>/frames/<idx>.jpg), and CACHE (default ~/.cache/krill-zed)
# SAM's masks, so runs after the first don't need the GPU and match. Models
# load from the krill-hf volume. LABELS, zed.sql's output, scores the boxes
# posed in the database instead of zed.json's; add --write /cache/zed.json to
# keep them.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
project=${KRILL_PROJECT:-krill-server}
frames=$(cd "${FRAMES:?set FRAMES to the directory holding the frames}" && pwd)
cache=${CACHE:-$HOME/.cache/krill-zed}
image=${KRILL_WORKER_IMAGE:-$(docker inspect --format '{{.Config.Image}}' "$project-worker-1")}
mkdir -p "$cache"

labels=()
if [ -n "${LABELS:-}" ]; then
    dir=$(cd "$(dirname "$LABELS")" && pwd)
    labels=(-v "$dir:/labels:ro")
    set -- --labels "/labels/$(basename "$LABELS")" "$@"
fi

docker run --rm \
    --device /dev/kfd --device /dev/dri -e HSA_OVERRIDE_GFX_VERSION=10.3.0 \
    -e PYTHONPATH=/src:/gen -e HF_HUB_OFFLINE=1 \
    -v "$repo/worker/src:/src:ro" -v "$repo/worker/gen:/gen:ro" \
    -v "$here:/kp:ro" -v "$frames:/frames:ro" -v "$cache:/cache" \
    "${labels[@]}" -v krill-hf:/root/.cache/huggingface \
    --entrypoint sh "$image" -c \
    'python /kp/zed.py --tracks /kp/zed.json --frames /frames --cache /cache "$@"; s=$?; chown -R '"$(id -u):$(id -g)"' /cache; exit $s' \
    sh "$@"
