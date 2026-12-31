#!/usr/bin/env bash
# Пошук секретів (gitleaks, закріплена версія + SHA-256). Вузькі винятки — .gitleaksignore.
# Результат: out/secrets.json. Код 1 — є витік; 2 — немає звіту/інструмента.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
GL_VERSION="${GL_VERSION:-8.30.1}"
GL_SHA256="${GL_SHA256:-551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb}"
if ! command -v gitleaks >/dev/null 2>&1; then
  tmp="$(mktemp -d)"
  fetch_verified "https://github.com/gitleaks/gitleaks/releases/download/v${GL_VERSION}/gitleaks_${GL_VERSION}_linux_x64.tar.gz" "$GL_SHA256" "$tmp/gl.tgz"
  tar -xzf "$tmp/gl.tgz" -C "$tmp" gitleaks
  mkdir -p "$HOME/.local/bin"
  mv "$tmp/gitleaks" "$HOME/.local/bin/gitleaks"
  export PATH="$HOME/.local/bin:$PATH"
fi
rc=0
gitleaks detect --no-git --source . --redact --report-format json --report-path "$OUT/secrets.json" --gitleaks-ignore-path .gitleaksignore || rc=$?
[ -s "$OUT/secrets.json" ] || { echo "gitleaks не створив звіт" >&2; exit 2; }
if [ "$rc" -ne 0 ]; then echo "gitleaks: знайдено витоки (код $rc)" >&2; exit 1; fi
log "gitleaks: витоків немає"
