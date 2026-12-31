#!/usr/bin/env bash
# Перед deployment: чи дозволено розгортати цей образ. Вхід: DIGEST, COMMIT, REGISTRY_IMAGE, GITHUB_REPOSITORY,
# GH_TOKEN (для gh). Перевіряє: формат входу; commit належить main; для commit є УСПІШНИЙ запуск ci.yml на main;
# образ за digest має label revision == commit. Інакше код 1 і deployment не виконується.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need docker
need gh
: "${DIGEST:?}" "${COMMIT:?}" "${REGISTRY_IMAGE:?}" "${GITHUB_REPOSITORY:?}"
[[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "DIGEST має вигляд sha256:<64 hex>" >&2; exit 2; }
[[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || { echo "COMMIT має бути повним SHA (40 hex)" >&2; exit 2; }
[[ "$REGISTRY_IMAGE" =~ ^ghcr\.io/[a-z0-9._-]+/[a-z0-9._/-]+$ ]] || { echo "REGISTRY_IMAGE некоректний" >&2; exit 2; }

git fetch --quiet origin main
if ! git merge-base --is-ancestor "$COMMIT" origin/main; then
  echo "commit $COMMIT не належить гілці main: розгортання заборонено" >&2; exit 1
fi
runs="$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?head_sha=$COMMIT&status=success&event=push&branch=main&per_page=1" --jq '.total_count')"
if [ "${runs:-0}" -lt 1 ]; then
  echo "для commit $COMMIT немає успішного запуску CI на main: розгортання заборонено" >&2; exit 1
fi
ref="$REGISTRY_IMAGE@$DIGEST"
docker pull "$ref" >/dev/null
rev="$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$ref")"
if [ "$rev" != "$COMMIT" ]; then
  echo "образ $ref зібрано з іншого commit ($rev), очікувався $COMMIT" >&2; exit 1
fi
log "дозволено: $ref ← commit $COMMIT (CI успішний, гілка main)"
