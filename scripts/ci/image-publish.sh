#!/usr/bin/env bash
# Публікація перевіреного образу в GHCR з довіреної ревізії. Вхід (змінні): REGISTRY_IMAGE (нижній регістр,
# ghcr.io/owner/secretbot), GITHUB_TOKEN, REGISTRY_USER, COMMIT, RUN_ID. Результат: out/release.json з повним digest.
# Образ НЕ збирається знову: завантажується той самий артефакт; ID звіряється перед push.
# shellcheck source=scripts/ci/lib.sh
. "$(dirname "$0")/lib.sh"
need docker
need python3
: "${REGISTRY_IMAGE:?}" "${GITHUB_TOKEN:?}" "${REGISTRY_USER:?}" "${COMMIT:?}"
[[ "$REGISTRY_IMAGE" =~ ^ghcr\.io/[a-z0-9._-]+/[a-z0-9._/-]+$ ]] || { echo "REGISTRY_IMAGE має бути у нижньому регістрі ghcr.io/owner/name" >&2; exit 2; }
[[ "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || { echo "COMMIT має бути повним SHA" >&2; exit 2; }

docker load -i "$OUT/image/secretbot-image.tar" >/dev/null
tag="$(cat "$OUT/image/image-tag.txt")"
want="$(cat "$OUT/image/image-id.txt")"
got="$(docker image inspect -f '{{.Id}}' "$tag")"
[ "$got" = "$want" ] || { echo "ID образу не збігається з перевіреним: $got != $want" >&2; exit 1; }

short="${COMMIT:0:12}"
docker tag "$tag" "$REGISTRY_IMAGE:sha-$short"
trap 'docker logout ghcr.io >/dev/null 2>&1 || true' EXIT
printf '%s' "$GITHUB_TOKEN" | docker login ghcr.io -u "$REGISTRY_USER" --password-stdin >/dev/null
docker push "$REGISTRY_IMAGE:sha-$short" | tee "$OUT/push.log"

digest="$(grep -Eo 'sha256:[0-9a-f]{64}' "$OUT/push.log" | tail -n 1)"
[ -n "$digest" ] || { echo "digest не знайдено у виводі push" >&2; exit 1; }
ref="$REGISTRY_IMAGE@$digest"

# Повторна перевірка за digest: витягуємо з реєстру саме те, що буде розгорнуто.
docker pull "$ref" >/dev/null
rev="$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$ref")"
[ "$rev" = "$COMMIT" ] || { echo "revision у образі ($rev) не збігається з commit ($COMMIT)" >&2; exit 1; }
vout="$(docker run --rm "$ref" -version)"
[[ "$vout" == *"commit=$COMMIT"* ]] || { echo "версія в образі не відповідає commit: $vout" >&2; exit 1; }
size="$(docker image inspect -f '{{.Size}}' "$ref")"
python3 - "$COMMIT" "$ref" "$digest" "$want" "$size" "${RUN_ID:-local}" >"$OUT/release.json" <<'PY'
import datetime, json, sys
c, ref, dg, iid, size, run = sys.argv[1:7]
print(json.dumps({"commit": c, "image_ref": ref, "digest": dg, "local_image_id": iid, "size_bytes": int(size),
                  "ci_run_id": run, "published_at": datetime.datetime.now(datetime.timezone.utc).isoformat()}, indent=2))
PY
log "опубліковано $ref"
