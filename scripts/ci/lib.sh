#!/usr/bin/env bash
# Спільні функції CI-скриптів (Linux, Bash). Підключається як: . "$(dirname "$0")/lib.sh"
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT="${OUT_DIR:-$ROOT/out}"
mkdir -p "$OUT"
cd "$ROOT"

log() { printf '[%s] %s\n' "$(date -u +%H:%M:%S)" "$*"; }

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "відсутня залежність: $1" >&2; exit 2; }
}

# Кількість пройдених тестів у виводі go test -json (захист від «нуль тестів = успіх»).
passed_tests() {
  { grep -E '"Action":"pass".*"Test":' "$1" || true; } | wc -l | tr -d ' '
}

# Перевіряє, що тестів виконано не менше мінімуму (політика: пропущений набір не є успіхом).
require_min_tests() {
  local file="$1" min="$2" name="$3" n
  n="$(passed_tests "$file")"
  log "$name: пройдено тестів $n (мінімум $min)"
  if [ "$n" -lt "$min" ]; then
    echo "$name: виконано лише $n тестів, очікувалось щонайменше $min — перевірку не виконано повністю" >&2
    exit 1
  fi
}

# Завантажує файл і перевіряє SHA-256 (захист ланцюга постачання інструментів).
fetch_verified() {
  local url="$1" sha="$2" dest="$3"
  curl -fsSL --retry 3 --max-time 120 -o "$dest" "$url"
  echo "$sha  $dest" | sha256sum -c - >/dev/null || { echo "контрольна сума не збігається для $url" >&2; exit 2; }
}
