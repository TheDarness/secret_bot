#!/usr/bin/env bash
# SCA: govulncheck (закріплена версія) для залежностей і стандартної бібліотеки. Потребує мережі до vuln.go.dev.
# Результат: out/sca.txt. Код 3 від govulncheck — є вразливості → блокування.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
GOVULNCHECK_VERSION="${GOVULNCHECK_VERSION:-v1.11.0}"
if ! command -v govulncheck >/dev/null 2>&1; then
  GOBIN="$HOME/.local/bin" go install "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION}"
  export PATH="$HOME/.local/bin:$PATH"
fi
go list -m all >"$OUT/sca-modules.txt"
rc=0
govulncheck ./... 2>&1 | tee "$OUT/sca.txt" || true
rc="${PIPESTATUS[0]}"
if [ "$rc" -ne 0 ]; then echo "SCA: знайдено вразливості або помилку (код $rc)" >&2; exit 1; fi
log "SCA: вразливостей не виявлено"
