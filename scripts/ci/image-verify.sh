#!/usr/bin/env bash
# Перевірка САМЕ зібраного образу: завантаження з артефакту, звірка ID, запуск проти fake-Telegram (smoke).
# Результат: out/smoke-image.json. Код 1 — ID не збігається або smoke невдалий.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need docker
need go
COMMIT="${COMMIT:-$(git rev-parse HEAD)}"
docker load -i "$OUT/image/secretbot-image.tar" >/dev/null
tag="$(cat "$OUT/image/image-tag.txt")"
want="$(cat "$OUT/image/image-id.txt")"
got="$(docker image inspect -f '{{.Id}}' "$tag")"
if [ "$got" != "$want" ]; then echo "ID образу змінився між етапами: $got != $want" >&2; exit 1; fi
log "ID образу збігається: $got"
mkdir -p "$OUT/bin"
go build -o "$OUT/bin/smoke" ./cmd/smoke
"$OUT/bin/smoke" -mode docker -image "$tag" -expect-commit "$COMMIT" -out "$OUT/smoke-image.json"
