#!/usr/bin/env bash
# Перевірка ЛОГІКИ deploy/deploy.sh без справжнього Docker (підставний docker у тимчасовому каталозі):
# успіх, оновлення, невідповідність commit, нездоровий образ → відкат, невдалий selftest → відкат,
# нездоровий образ без попереднього, некоректний вхід. Це не заміна реального розгортання на хості.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
mkdir -p "$WORK/bin" "$WORK/app" "$WORK/state"

# ---- підставний docker ----
cat >"$WORK/bin/docker" <<'MOCK'
#!/usr/bin/env bash
S="$MOCK_STATE"
img_field() { awk -v r="$1" -v n="$2" '$1==r {print $n}' "$S/images.tsv"; }   # 2=id 3=commit
case "$1" in
  login|logout) exit 0 ;;
  pull) grep -q "^$2[[:space:]]" "$S/images.tsv" || { echo "pull failed" >&2; exit 1; }; exit 0 ;;
  image)  # image inspect -f FORMAT REF
    fmt="$4"; ref="$5"
    grep -q "^$ref[[:space:]]" "$S/images.tsv" || exit 1
    case "$fmt" in *Labels*) img_field "$ref" 3 ;; *.Id*) img_field "$ref" 2 ;; esac ;;
  inspect)
    if [ "$2" != "-f" ]; then [ -f "$S/current" ] && exit 0 || exit 1; fi
    [ -f "$S/current" ] || exit 1
    cur="$(cat "$S/current")"
    case "$3" in
      *Config.Image*) echo "$cur" ;;
      *State.Status*) echo running ;;
      *State.StartedAt*) cat "$S/started" ;;
      *Health.Status*) if grep -qx "$cur" "$S/unhealthy" 2>/dev/null; then echo unhealthy; else echo healthy; fi ;;
      '{{.Image}}') img_field "$cur" 2 ;;
    esac ;;
  compose)
    shift
    while [ "$1" != "up" ] && [ "$1" != "stop" ] && [ $# -gt 0 ]; do shift; done
    if [ "$1" = "up" ]; then echo "$SECRETBOT_IMAGE" >"$S/current"; date -u +%Y-%m-%dT%H:%M:%SZ >"$S/started"; fi
    exit 0 ;;
  exec)
    cur="$(cat "$S/current")"
    case "$4" in
      -version) echo "secretbot version=x commit=$(img_field "$cur" 3) built=t go=g platform=p" ;;
      -selftest) if grep -qx "$cur" "$S/selftest_fail" 2>/dev/null; then echo "selftest failed: 401" >&2; exit 1; else echo "selftest ok username=bot id=1"; fi ;;
    esac ;;
esac
MOCK
chmod +x "$WORK/bin/docker"
export PATH="$WORK/bin:$PATH" MOCK_STATE="$WORK/state" APP_DIR="$WORK/app" COMPOSE_FILE="$WORK/compose.yml" READY_TIMEOUT=3
: >"$COMPOSE_FILE"

h64() { printf '%064d' "$1"; }
A="ghcr.io/o/secretbot@sha256:$(h64 1)"; B="ghcr.io/o/secretbot@sha256:$(h64 2)"; C="ghcr.io/o/secretbot@sha256:$(h64 3)"
CA="$(printf 'a%.0s' {1..40})"; CB="$(printf 'b%.0s' {1..40})"; CC="$(printf 'c%.0s' {1..40})"
{
  printf '%s\tsha256:id-a\t%s\n' "$A" "$CA"
  printf '%s\tsha256:id-b\t%s\n' "$B" "$CB"
  printf '%s\tsha256:id-c\t%s\n' "$C" "$CB"   # образ C має label від іншого commit
} >"$WORK/state/images.tsv"

fails=0
log_has() {
  if grep -q "$1" "$APP_DIR/deployments.log"; then echo "PASS  журнал: $2"; else echo "FAIL  журнал: $2"; fails=$((fails + 1)); fi
}
ok() { if [ "$1" = "$2" ]; then echo "PASS $3"; else echo "FAIL $3 (отримано $1, очікувалось $2)"; fails=$((fails + 1)); fi; }
deploy() { IMAGE_REF="$1" EXPECTED_COMMIT="$2" bash "$ROOT/deploy/deploy.sh" >"$WORK/last.log" 2>&1; echo $?; }
reset() { rm -f "$WORK/state/current" "$WORK/state/unhealthy" "$WORK/state/selftest_fail" "$WORK/app/"*; }

reset
ok "$(deploy "$A" "$CA")" 0 "перше розгортання на порожньому хості"
ok "$(cat "$WORK/state/current")" "$A" "  працює образ A"
ok "$(deploy "$B" "$CB")" 0 "оновлення A → B"
ok "$(cat "$APP_DIR/previous.ref")" "$A" "  previous.ref = A"
ok "$(cat "$APP_DIR/current.ref")" "$B" "  current.ref = B"

ok "$(deploy "$C" "$CC")" 1 "commit у label не збігається з очікуваним → відмова"
ok "$(cat "$WORK/state/current")" "$B" "  працюючий застосунок НЕ змінено (лишився B)"

reset
deploy "$A" "$CA" >/dev/null
echo "$B" >"$WORK/state/unhealthy"
ok "$(deploy "$B" "$CB")" 1 "нездоровий B → невдача"
ok "$(cat "$WORK/state/current")" "$A" "  автоматичний відкат: знову працює A"
log_has "ВІДКАТ до $A" "є запис про відкат до A"

reset
deploy "$A" "$CA" >/dev/null
echo "$B" >"$WORK/state/selftest_fail"
ok "$(deploy "$B" "$CB")" 1 "selftest B невдалий → невдача"
ok "$(cat "$WORK/state/current")" "$A" "  відкат до A"

reset
echo "$B" >"$WORK/state/unhealthy"
ok "$(deploy "$B" "$CB")" 1 "нездоровий B на порожньому хості → невдача"
log_has "відкат неможливий" "повідомлено, що відкат неможливий"

ok "$(deploy "ghcr.io/o/secretbot:latest" "$CA")" 2 "tag замість digest відхиляється"
ok "$(deploy "$A" "abc")" 2 "короткий commit відхиляється"
ok "$(deploy "$A; rm -rf /" "$CA")" 2 "ін'єкція в IMAGE_REF відхиляється"

if [ "$fails" -gt 0 ]; then echo "логіка deploy.sh: невдач $fails" >&2; exit 1; fi
log "логіка deploy.sh: усі перевірки пройдено"
