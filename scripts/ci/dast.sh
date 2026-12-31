#!/usr/bin/env bash
# DAST бота без HTTP: раннер сценаріїв безпеки проти справжнього процесу й fake-Telegram. Звіт: out/dast.json.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
mkdir -p "$OUT/bin"
go build -o "$OUT/bin/bot" ./cmd/bot
go build -o "$OUT/bin/dastrunner" ./cmd/dastrunner
timeout 600 "$OUT/bin/dastrunner" -bot "$OUT/bin/bot" -label ci -rev "${GITHUB_SHA:-local}" -out "$OUT/dast.json"
log "DAST: сценарії виконано без невдач"
