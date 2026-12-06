#!/usr/bin/env bash
# Spike: track the ZED tracks' sheets as rectangles in 3D from both eyes and
# score them against zed.py's tracking on the same boxes. See stereo.py.
#
#   FRAMES=~/zed-frames CAMERA=~/zed-frames/camera.json CACHE=~/.cache/krill-zed \
#       BASELINE=~/zed-frames/baseline-keypoints.json scripts/keypoints/stereo.sh
#
# FRAMES holds the left frames laid out as the bucket is, RIGHT (default
# FRAMES) the right ones, CAMERA the import's camera.json, CACHE zed.sh's
# SAM masks and BASELINE zed.sh --json's output; OVERLAYS gets each posed
# box drawn. Needs no GPU.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
project=${KRILL_PROJECT:-krill-server}
frames=$(cd "${FRAMES:?set FRAMES to the directory holding the left frames}" && pwd)
right=$(cd "${RIGHT:-$frames}" && pwd)
camera=$(cd "$(dirname "${CAMERA:?set CAMERA to the camera.json the import stored}")" && pwd)/$(basename "$CAMERA")
image=${KRILL_WORKER_IMAGE:-$(docker inspect --format '{{.Config.Image}}' "$project-worker-1")}

mounts=(-v "$here:/kp:ro" -v "$frames:/frames:ro" -v "$right:/right:ro" -v "$camera:/camera.json:ro")
if [ -n "${CACHE:-}" ]; then
    mounts+=(-v "$(cd "$CACHE" && pwd):/cache:ro")
    set -- --cache /cache "$@"
fi
if [ -n "${BASELINE:-}" ]; then
    mounts+=(-v "$(cd "$(dirname "$BASELINE")" && pwd)/$(basename "$BASELINE"):/baseline.json:ro")
    set -- --baseline /baseline.json "$@"
fi
if [ -n "${OVERLAYS:-}" ]; then
    mkdir -p "$OVERLAYS"
    mounts+=(-v "$(cd "$OVERLAYS" && pwd):/overlays")
    set -- --overlays /overlays "$@"
fi

docker run --rm --user "$(id -u):$(id -g)" "${mounts[@]}" --entrypoint python "$image" \
    /kp/stereo.py --tracks /kp/zed.json --frames /frames --right /right --camera /camera.json "$@"
