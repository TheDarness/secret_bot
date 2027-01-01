#!/usr/bin/env bash
# Навантажувальний експеримент NFR-05 — окремий РУЧНИЙ режим (не входить до швидкого пайплайну).
# Ціль лише локальна (SecretService у процесі генератора). Жорсткі межі: користувачів ≤ 50, вимір ≤ 30 с, 3 повтори.
# Результати: out/load-trial.json, out/load-run{1,2,3}.json (+ .csv). Висновок стосується умов shared runner.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
WORKERS="${WORKERS:-50}"
DURATION="${DURATION:-10}"
MAX_P95_MS="${MAX_P95_MS:-50}"
case "$WORKERS" in ''|*[!0-9]*) echo "WORKERS має бути числом" >&2; exit 2;; esac
case "$DURATION" in ''|*[!0-9]*) echo "DURATION має бути числом" >&2; exit 2;; esac
if [ "$WORKERS" -lt 1 ] || [ "$WORKERS" -gt 50 ] || [ "$DURATION" -lt 1 ] || [ "$DURATION" -gt 30 ]; then
  echo "параметри поза дозволеними межами (workers 1..50, duration 1..30)" >&2; exit 2
fi
mkdir -p "$OUT/bin"
go build -o "$OUT/bin/loadtest" ./cmd/loadtest
rev="${GITHUB_SHA:-local}"
"$OUT/bin/loadtest" -mode service -workers 5 -duration 2s -label trial -rev "$rev" -max-p95-ms "$MAX_P95_MS" -out "$OUT/load-trial.json" >/dev/null
log "пробний запуск пройдено"
rc=0
for i in 1 2 3; do
  "$OUT/bin/loadtest" -mode service -workers "$WORKERS" -duration "${DURATION}s" -label "run$i" -rev "$rev" \
    -max-p95-ms "$MAX_P95_MS" -out "$OUT/load-run$i.json" -raw "$OUT/load-run$i.csv" >/dev/null || rc=1
done
exit "$rc"
