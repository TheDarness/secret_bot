#!/usr/bin/env bash
# Модульні тести: gofmt, go vet, go test -race для internal/* крім telegram/fakegram, покриття.
# Результати: out/unit.json, out/cover-unit.out, out/coverage-unit.txt. Код: 0 успіх, 1 невдача, 2 немає залежності.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need go
log "go: $(go version)"

unformatted="$(gofmt -l .)"
if [ -n "$unformatted" ]; then echo "gofmt: неформатовані файли:" >&2; echo "$unformatted" >&2; exit 1; fi
go vet ./...
go vet -tags e2e ./...

mapfile -t pkgs < <(go list ./internal/... | grep -v -E '/(telegram|fakegram)$')
race=()
if [ "${RACE:-1}" = "1" ]; then race=(-race); fi

rc=0
timeout 420 go test -count=1 "${race[@]}" -timeout 360s -json -coverprofile="$OUT/cover-unit.out" "${pkgs[@]}" >"$OUT/unit.json" || rc=$?
go tool cover -func="$OUT/cover-unit.out" >"$OUT/coverage-unit.txt" || true
tail -n 1 "$OUT/coverage-unit.txt" || true
if [ "$rc" -ne 0 ]; then echo "модульні тести: невдача (код $rc), деталі в out/unit.json" >&2; exit 1; fi
require_min_tests "$OUT/unit.json" "${MIN_TESTS_UNIT:-70}" "модульні тести"
log "модульні тести: пройдено"
