#!/usr/bin/env bash
# Ручне повернення до попереднього відомого робочого образу (APP_DIR/previous.ref, записує deploy.sh).
# Образ береться з локального кешу Docker; commit визначається за label образу.
set -euo pipefail
APP_DIR="${APP_DIR:-/opt/secretbot}"
prev="$(cat "$APP_DIR/previous.ref" 2>/dev/null || true)"
[ -n "$prev" ] || { echo "попереднього образу немає (previous.ref порожній)" >&2; exit 1; }
commit="$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$prev")"
exec env IMAGE_REF="$prev" EXPECTED_COMMIT="$commit" bash "$(dirname "$0")/deploy.sh"
