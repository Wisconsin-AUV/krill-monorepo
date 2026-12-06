#!/usr/bin/env bash
# Measure smaller ways to store SAM embeddings, on the clips in clips.json.
# See shrink.py and README.md.
#
#   scripts/embeddings/shrink.sh sizes --every 3 --out /out/sizes.json
#   scripts/embeddings/shrink.sh agree GX012078 --out /out/agree-GX012078.json
#   scripts/embeddings/shrink.sh report /out
#
# CACHE (default ~/.cache/krill-embeddings) holds the clips' frames and
# embeddings, copied read-only from the server's MinIO on first use, and the
# zstandard package the worker image lacks. OUT (default
# /tmp/krill-embeddings) is mounted at /out. Set GPU_LOCK to a file to take
# turns with others on the GPU.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
deploy=${KRILL_DEPLOY:-/srv/krill/app/deploy}
project=${KRILL_PROJECT:-krill-server}
cache=${CACHE:-$HOME/.cache/krill-embeddings}
out=${OUT:-/tmp/krill-embeddings}
image=${KRILL_WORKER_IMAGE:-$(docker inspect --format '{{.Config.Image}}' "$project-worker-1")}
mkdir -p "$cache/data" "$cache/pylib" "$out"

# deploy/.env has unquoted values with spaces, so it can't be sourced.
env_value() { grep -m1 "^$1=" "$deploy/.env" | cut -d= -f2-; }
bucket=$(env_value KRILL_S3_BUCKET || true)
bucket=${bucket:-krill}

missing=$(python3 - "$here/clips.json" "$cache/data" <<'EOF'
import json, os, sys
spec = json.load(open(sys.argv[1]))
for group in ("clips", "sizes"):
    for g in spec[group].values():
        for kind in ["embeddings"] + (["frames"] if group == "clips" else []):
            ext = "jpg" if kind == "frames" else "pt"
            for i in range(*g["frames"]):
                key = f"videos/{g['video']}/{kind}/{i:06d}.{ext}"
                if not os.path.exists(os.path.join(sys.argv[2], key)):
                    print(key)
EOF
)
if [ -n "$missing" ]; then
    mc_host="http://$(env_value KRILL_S3_ACCESS_KEY):$(env_value KRILL_S3_SECRET_KEY)@minio:9000"
    for dir in $(dirname $missing | sort -u); do
        mkdir -p "$cache/data/$dir"
        mapfile -t srcs < <(grep "^$dir/" <<<"$missing" | sed "s|^|prod/$bucket/|")
        docker run --rm --network "${project}_default" --user "$(id -u):$(id -g)" -e HOME=/tmp \
            -e MC_HOST_prod="$mc_host" -v "$cache/data:/data" \
            cgr.dev/chainguard/minio-client cp --quiet "${srcs[@]}" "/data/$dir/" >/dev/null
    done
fi

if [ ! -d "$cache/pylib/zstandard" ]; then
    docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$cache/pylib:/pylib" \
        --entrypoint python "$image" -m pip install --quiet --target /pylib zstandard
fi

lock=()
if [ -n "${GPU_LOCK:-}" ]; then
    lock=(flock "$GPU_LOCK")
fi
"${lock[@]}" docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp \
    --device /dev/kfd --device /dev/dri -e HSA_OVERRIDE_GFX_VERSION=10.3.0 \
    --group-add "$(stat -c %g /dev/kfd)" --group-add "$(stat -c %g /dev/dri/card0)" \
    -e PYTHONPATH=/src:/pylib -e HF_HUB_OFFLINE=1 -e HF_HOME=/hf \
    -v "$repo/worker/src:/src:ro" -v "$here:/emb:ro" -v "$cache/data:/data:ro" \
    -v "$cache/pylib:/pylib:ro" -v "$out:/out" -v krill-hf:/hf:ro \
    --entrypoint python "$image" /emb/shrink.py "$@"
