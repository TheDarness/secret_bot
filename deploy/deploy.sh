#!/usr/bin/env bash
# Виконується НА deployment-host (CI викликає self-hosted runner локально). Розгортає ПЕРЕВІРЕНИЙ образ за digest без повторного
# складання; підтверджує готовність, версію й самоперевірку; при невдачі автоматично повертає попередній образ.
# Вхід: IMAGE_REF (repo@sha256:…), EXPECTED_COMMIT (40 hex). Опційно: GHCR_USER і GHCR_TOKEN (лише читання).
# Код: 0 успіх; 1 невдача (виконано відкат, якщо був попередній образ); 2 некоректний вхід.
set -euo pipefail
APP_DIR="${APP_DIR:-/opt/secretbot}"
COMPOSE_FILE="${COMPOSE_FILE:-$APP_DIR/compose.yml}"
NAME="${CONTAINER_NAME:-secretbot}"
READY_TIMEOUT="${READY_TIMEOUT:-120}"
IMAGE_REF="${IMAGE_REF:?IMAGE_REF не задано}"
EXPECTED_COMMIT="${EXPECTED_COMMIT:?EXPECTED_COMMIT не задано}"

[[ "$IMAGE_REF" =~ ^[a-z0-9._/-]+@sha256:[0-9a-f]{64}$ ]] || { echo "IMAGE_REF має бути посиланням за digest" >&2; exit 2; }
[[ "$EXPECTED_COMMIT" =~ ^[0-9a-f]{40}$ ]] || { echo "EXPECTED_COMMIT має бути повним SHA" >&2; exit 2; }
mkdir -p "$APP_DIR"

log() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*" | tee -a "$APP_DIR/deployments.log"; }
dc() { local img="$1"; shift; SECRETBOT_IMAGE="$img" docker compose -f "$COMPOSE_FILE" "$@"; }

if [ -n "${GHCR_TOKEN:-}" ]; then
  trap 'docker logout ghcr.io >/dev/null 2>&1 || true' EXIT
  printf '%s' "$GHCR_TOKEN" | docker login ghcr.io -u "${GHCR_USER:?GHCR_USER не задано}" --password-stdin >/dev/null
fi

previous=""
if docker inspect "$NAME" >/dev/null 2>&1; then previous="$(docker inspect -f '{{.Config.Image}}' "$NAME")"; fi
printf '%s\n' "$previous" >"$APP_DIR/previous.ref"
log "deploy start ref=$IMAGE_REF previous=${previous:-none} commit=$EXPECTED_COMMIT"

docker pull "$IMAGE_REF" >/dev/null
rev="$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$IMAGE_REF")"
if [ "$rev" != "$EXPECTED_COMMIT" ]; then
  log "FAIL revision label $rev != $EXPECTED_COMMIT; запущений застосунок не змінювався"
  exit 1
fi
want_id="$(docker image inspect -f '{{.Id}}' "$IMAGE_REF")"

# wait_ready <ref> <image-id> <not-before-epoch>: контейнер новий, з потрібним образом і healthy.
wait_ready() {
  local ref="$1" id="$2" since="$3" end st running_id started
  end=$(( $(date +%s) + READY_TIMEOUT ))
  while [ "$(date +%s)" -lt "$end" ]; do
    if docker inspect "$NAME" >/dev/null 2>&1; then
      st="$(docker inspect -f '{{.State.Status}}' "$NAME")"
      if [ "$st" = "exited" ] || [ "$st" = "dead" ]; then log "контейнер завершився ($st)"; return 1; fi
      running_id="$(docker inspect -f '{{.Image}}' "$NAME")"
      started="$(date -d "$(docker inspect -f '{{.State.StartedAt}}' "$NAME")" +%s)"
      if [ "$running_id" = "$id" ] && [ "$started" -ge "$since" ] \
         && [ "$(docker inspect -f '{{.State.Health.Status}}' "$NAME")" = "healthy" ]; then
        return 0
      fi
    fi
    sleep 2
  done
  log "готовність не підтверджено за ${READY_TIMEOUT} с для $ref"
  return 1
}

rollback() {
  if [ -z "$previous" ]; then
    log "відкат неможливий: попереднього образу немає; зупиняю нову версію"
    dc "$IMAGE_REF" stop >/dev/null 2>&1 || true
    return 1
  fi
  log "ВІДКАТ до $previous"
  local pid since
  pid="$(docker image inspect -f '{{.Id}}' "$previous")"
  since=$(date +%s)
  dc "$previous" up -d --no-build --pull never --force-recreate >/dev/null
  if wait_ready "$previous" "$pid" "$since"; then log "відкат виконано, попередній образ здоровий"; else log "ВІДКАТ НЕ ПІДТВЕРДЖЕНО"; fi
}

since=$(date +%s)
dc "$IMAGE_REF" up -d --no-build --pull never --force-recreate >/dev/null

ok=1
if ! wait_ready "$IMAGE_REF" "$want_id" "$since"; then ok=0; fi
if [ "$ok" = 1 ]; then
  vout="$(docker exec "$NAME" /bot -version || true)"
  if [[ "$vout" != *"commit=$EXPECTED_COMMIT"* ]]; then log "версія в контейнері не відповідає commit: $vout"; ok=0; fi
fi
if [ "$ok" = 1 ]; then
  if ! sout="$(docker exec "$NAME" /bot -selftest 2>&1)"; then log "selftest невдалий: $sout"; ok=0; else log "$sout"; fi
fi

if [ "$ok" = 0 ]; then
  log "FAIL розгортання $IMAGE_REF"
  rollback || true
  exit 1
fi
printf '%s\n' "$IMAGE_REF" >"$APP_DIR/current.ref"
log "OK розгорнуто $IMAGE_REF (image id $want_id), версія й selftest підтверджені"
