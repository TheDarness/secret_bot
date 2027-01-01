#!/usr/bin/env bash
# Інтеграційні тести: шлюз бота + реальні service/storage/crypto/ratelimit і HTTP-клієнт проти httptest-сервера.
# Результати: out/integration.json, out/cover-integration.out. Telegram не використовується.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
race=()
if [ "${RACE:-1}" = "1" ]; then race=(-race); fi
rc=0
timeout 300 go test -count=1 "${race[@]}" -timeout 240s -json -coverprofile="$OUT/cover-integration.out" ./internal/telegram >"$OUT/integration.json" || rc=$?
if [ "$rc" -ne 0 ]; then echo "інтеграційні тести: невдача (код $rc), деталі в out/integration.json" >&2; exit 1; fi
require_min_tests "$OUT/integration.json" "${MIN_TESTS_INTEGRATION:-40}" "інтеграційні тести"
log "інтеграційні тести: пройдено"
