#!/usr/bin/env bash
# Складання образу ОДИН раз (linux/amd64) і збереження як артефакт: out/image/secretbot-image.tar.
# Запис: image-id.txt, image-meta.json (commit, ID, розмір). Далі образ лише завантажується (docker load),
# а не збирається повторно: ID образу має збігатися на всіх етапах.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need docker
need python3
COMMIT="${COMMIT:-$(git rev-parse HEAD)}"
VERSION="${VERSION:-ci-${COMMIT:0:12}}"
BUILD_TIME="${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
TAG="secretbot:ci-${COMMIT:0:12}"
mkdir -p "$OUT/image"

docker build --platform linux/amd64 \
  --build-arg "VERSION=$VERSION" --build-arg "COMMIT=$COMMIT" --build-arg "BUILD_TIME=$BUILD_TIME" \
  -t "$TAG" .
id="$(docker image inspect -f '{{.Id}}' "$TAG")"
size="$(docker image inspect -f '{{.Size}}' "$TAG")"
plat="$(docker image inspect -f '{{.Os}}/{{.Architecture}}' "$TAG")"
[ "$plat" = "linux/amd64" ] || { echo "платформа образу $plat, очікувалась linux/amd64" >&2; exit 1; }
docker save -o "$OUT/image/secretbot-image.tar" "$TAG"
printf '%s\n' "$id" >"$OUT/image/image-id.txt"
printf '%s\n' "$TAG" >"$OUT/image/image-tag.txt"
python3 - "$COMMIT" "$VERSION" "$id" "$size" "$plat" "$TAG" >"$OUT/image/image-meta.json" <<'PY'
import json, sys
c, v, i, s, p, t = sys.argv[1:7]
print(json.dumps({"commit": c, "version": v, "image_id": i, "size_bytes": int(s), "platform": p, "local_tag": t}, indent=2))
PY
log "образ зібрано: $TAG, ID $id, розмір $size байт, платформа $plat"
