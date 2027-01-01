#!/usr/bin/env bash
# SAST (gosec, закріплена версія + SHA-256) і політика блокування. Результати: out/sast.json|.sarif|.log.
# Блокує: знахідки, помилки аналізу, нуль файлів, розбіжність охоплення, нові #nosec понад дозволене.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
need python3
GOSEC_VERSION="${GOSEC_VERSION:-2.31.0}"
GOSEC_SHA256="${GOSEC_SHA256:-2b7a0a078ae4a524459181d8eec8fb993a171c6038ffc9c0b3e8d2223f0e5cf0}"
MAX_NOSEC="${MAX_NOSEC:-6}"

have=""
if command -v gosec >/dev/null 2>&1; then have="$(gosec -version 2>&1 || true)"; fi
if [[ "$have" != *"Version: ${GOSEC_VERSION}"* ]]; then
  tmp="$(mktemp -d)"
  fetch_verified "https://github.com/securego/gosec/releases/download/v${GOSEC_VERSION}/gosec_${GOSEC_VERSION}_linux_amd64.tar.gz" "$GOSEC_SHA256" "$tmp/gosec.tgz"
  tar -xzf "$tmp/gosec.tgz" -C "$tmp" gosec
  mkdir -p "$HOME/.local/bin"
  mv "$tmp/gosec" "$HOME/.local/bin/gosec"
  export PATH="$HOME/.local/bin:$PATH"
fi
log "$(gosec -version 2>&1 | grep Version)"

expected="$(go list -f '{{range .GoFiles}}{{.}} {{end}}' ./... | wc -w | tr -d ' ')"
# Код завершення gosec не є рішенням: рішення приймає gate_gosec.py за звітом.
gosec -exclude-dir=security/control -fmt=json -out="$OUT/sast.json" ./... >"$OUT/sast.log" 2>&1 || true
gosec -exclude-dir=security/control -fmt=sarif -out="$OUT/sast.sarif" ./... >/dev/null 2>&1 || true
python3 "$ROOT/scripts/ci/gate_gosec.py" "$OUT/sast.json" "$expected" "$MAX_NOSEC"
