# syntax=docker/dockerfile:1
# Складання й запуск відокремлені. Ціль образу: linux/amd64 — задається явно під час складання:
#   docker build --platform linux/amd64 ...  (scripts/ci/image-build.sh); smoke-перевірка підтверджує платформу.
ARG GO_IMAGE=golang:1.25-alpine
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot

FROM ${GO_IMAGE} AS build
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown
WORKDIR /src
# Лише потрібні для збірки файли (решту відсікає .dockerignore): без .git, .env, звітів і тестових даних.
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
      -ldflags="-s -w -X secretbot/internal/version.Version=${VERSION} -X secretbot/internal/version.Commit=${COMMIT} -X secretbot/internal/version.BuildTime=${BUILD_TIME}" \
      -o /out/bot ./cmd/bot

FROM ${RUNTIME_IMAGE}
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.title="secretbot" \
      org.opencontainers.image.description="Telegram-бот одноразових секретів" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_TIME}"
COPY --from=build /out/bot /bot
# Не root (uid 65532 з образу distroless). Секрети передаються лише змінними середовища під час запуску.
USER 65532:65532
ENV HEALTH_FILE=/tmp/secretbot.health
# Готовність = свіжий успішний запит до Telegram (див. internal/health), а не лише наявність процесу.
HEALTHCHECK --interval=15s --timeout=5s --start-period=40s --retries=3 CMD ["/bot", "-healthcheck"]
# SIGTERM обробляється: бот завершується з кодом 0.
STOPSIGNAL SIGTERM
ENTRYPOINT ["/bot"]
