# CI/CD і розгортання (ЛР №12)

## Схема
Граф jobs: `docs/ci-graph.png` (джерело `docs/ci-graph.dot`).

| Workflow | Подія | Що робить | Секрети |
|---|---|---|---|
| `ci.yml` | push і pull_request (зокрема з форків), ручний | test → (sast ∥ secrets ∥ sca ∥ dast) → image-build → image-verify → publish (лише push у main) | немає; publish використовує лише `GITHUB_TOKEN` з `packages: write` |
| `deploy.yml` | ручний (`workflow_dispatch`) лише з main | verify-release → deploy (environment `production`) | немає власних secrets; deploy-job виконується на self-hosted runner, читає образ токеном job (`packages: read`) |
| `load.yml` | ручний | навантаження NFR-05 проти локальної цілі (SecretService), 3 виміри | немає |

### Правила переходів
- `image-build` стартує лише після успіху `test`, `sast`, `secrets`, `sca`, `dast` (`needs`). `publish` — лише після `image-verify` і лише для push у `main`.
- PR із форка не має доступу до секретів і не може опублікувати образ (подія `pull_request`, а не `pull_request_target`).
- `deploy` вимагає `verify-release`: commit належить `main`, для нього є успішний запуск `ci.yml` (event=push, branch=main), а `org.opencontainers.image.revision` образу за digest дорівнює commit.
- Образ збирається **один раз** (`image-build`), далі передається артефактом (`docker save`/`load`) з перевіркою image ID на кожному етапі; в реєстр публікується саме він; на хост іде за digest (`repo@sha256:…`), без повторного складання.
- Скасування застарілих перевірок: `concurrency` з `cancel-in-progress` для гілок і PR, але не для `main`. Deployment не скасовується (`cancel-in-progress: false`).

### Політика блокування SAST (`scripts/ci/gate_gosec.py`)
Блокує: знахідки; помилки аналізатора; нуль перевірених файлів; кількість оброблених файлів ≠ `go list`; кількість `#nosec` понад `MAX_NOSEC` (нове придушення вимагає запису в `docs/security/suppressions.md` і підвищення ліміту в тому самому PR). Код 0 процесу gosec не довіряється — аналізується звіт.

### Тайм-аути, звіти, retention
Кожен job має `timeout-minutes` (5–20). Звіти завантажуються з `if: always()`, тобто й після невдачі; retention звітів 7 днів, образу-артефакту 1 день, `release.json` 30 днів, доказів розгортання 30 днів.

## Налаштування репозиторію (один раз)
1. Settings → Actions → General: Workflow permissions = *Read repository contents* (не Read and write); дозволити actions від GitHub.
2. Settings → Actions → General → *Fork pull request workflows*: *Require approval for all outside collaborators* (репозиторій публічний, а на self-hosted runner не має потрапити чужий код).
3. Settings → Environments → створити `production`; додати *Required reviewers* (власник) і обмежити *Deployment branches* до `main`.
4. Settings → Actions → Runners: додати self-hosted runner (Linux x64) із міткою `secretbot-deploy` на deployment-host за `docs/DEPLOY-HOST.md`. Лише job `deploy` має `runs-on` цього runner; решта workflow виконується на hosted runner.
5. Секрети застосунку (`BOT_TOKEN`, `MASTER_SECRET_KEY`) лежать лише у файлі `/opt/secretbot/secretbot.env` на хості (chmod 600), не в GitHub і не в образі.
6. Образ GHCR читається токеном job (`packages: read`); після першої публікації переконатися, що пакет пов'язаний із репозиторієм (Package settings → Manage Actions access).

## Шлях bad / fixed pipeline (розділ 9 умови)
1. `git switch -c lab12/bad-tests && git apply demo/bad-test.patch && git commit -am "demo: bad boundary" && git push -u origin HEAD` → відкрити PR: job `test` червоний (звіт `test-reports`), `image-build`, `publish`, deploy не виконуються.
2. Для SAST: `git apply demo/bad-sast.patch` → тести зелені, але `sast` червоний (G404), доставлення зупинено.
3. `git revert` дефекту (або видалити гілку), повторити — pipeline зелений; злити в `main`; `publish` створює digest.
4. Зафіксувати run ID червоного й зеленого запусків, скріншоти/експорт.

## Експлуатація
- **Версія запущеного бота:** `docker exec secretbot /bot -version` (commit, збірка, Go); також рядок `bot started … commit=…` у `docker logs secretbot`.
- **Готовність:** `docker inspect -f '{{.State.Health.Status}}' secretbot` та `docker exec secretbot /bot -healthcheck`. Готовність = успішний запит до Telegram не пізніше ніж 90 с тому.
- **Самоперевірка токена/API:** `docker exec secretbot /bot -selftest` (getMe).
- **Діагностика:** `docker logs --tail 100 secretbot`; `/opt/secretbot/deployments.log` на хості.
- **Розгортання:** Actions → Deploy → Run workflow на `main`: `digest` і `commit` з `release.json` (артефакт `release` публікуючого запуску).
- **Відновлення:** автоматично при невдалому розгортанні (`deploy.sh`); вручну — запустити Deploy з попереднім digest і commit або `bash /opt/secretbot/rollback.sh` на хості.
- **Дані:** секрети зберігаються лише в пам'яті бота; перезапуск контейнера і повернення образу знищують усі непрочитані секрети (міграцій немає, сумісність даних не потрібна).
- **Завершення стенду:** `docker compose -f /opt/secretbot/compose.yml down`; видалити self-hosted runner (Settings → Actions → Runners → Remove; `./svc.sh uninstall`); відкликати токен тестового бота в @BotFather (`/revoke` або `/deletebot`) і видалити `/opt/secretbot/secretbot.env`; видалити непотрібні версії образів (збережіть образ для відновлення до завершення захисту); експортувати докази (`release.json`, run ID, `deployment-evidence`).

## План квот
Оцінка часу (локально виміряно на Linux 1 vCPU, без завантаження образів і інструментів; на runner очікується в 2–3 рази більше плюс 20–40 с на старт job):

| Job | Локально | Очікування на runner |
|---|---|---|
| test (unit, integration, e2e) | ≈ 36 с | 2–3 хв |
| sast | ≈ 10 с | ≈ 1 хв |
| secrets | ≈ 3 с | ≈ 0,5 хв |
| sca | потребує мережі | ≈ 1,5 хв |
| dast | ≈ 16 с | ≈ 1,5 хв |
| image-build | не вимірювалось (немає Docker) | 2–4 хв |
| image-verify | не вимірювалось | 2–3 хв |
| publish | не вимірювалось | ≈ 1–2 хв |

Орієнтовно 12–16 хв обчислень на повний запуск (кожен job округлюється до хвилини, паралельні jobs підсумовуються). Для приватного репозиторію з бюджетом ≈ 2000 хв/міс це близько 120 повних запусків; PR-запуски повторюються, тому корисні `concurrency` і короткий retention. Фактичні значення з GitHub (Settings → Billing / usage) внесіть у звіт.
