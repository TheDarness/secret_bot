#!/usr/bin/env bash
# Наскрізні тести: справжній бінарник бота як окремий процес + локальний fake-Telegram.
# Результат: out/e2e.json.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
rc=0
timeout 360 go test -tags e2e -count=1 -timeout 300s -json ./e2e >"$OUT/e2e.json" || rc=$?
if [ "$rc" -ne 0 ]; then echo "E2E: невдача (код $rc), деталі в out/e2e.json" >&2; exit 1; fi
require_min_tests "$OUT/e2e.json" "${MIN_TESTS_E2E:-11}" "E2E"
log "E2E: пройдено"
