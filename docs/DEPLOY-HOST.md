# Підготовка deployment-host

Бот працює через long polling і не слухає порт, тому штучний вебзастосунок не створюється. Deployment-host — власний ПК студента: Ubuntu 24.04 у WSL2 з Docker Engine і GitHub Actions self-hosted runner. Входів із мережі не відкривається: runner сам звертається до GitHub, контейнер — до `api.telegram.org`. Запуск лише у тимчасовому hosted runner не зараховується як розгортання.

1. WSL2 і Ubuntu 24.04 (`wsl --install -d Ubuntu-24.04`), systemd увімкнено; Docker Engine і плагін Compose встановлено; користувач у групі `docker`.
2. Каталог застосунку: `sudo install -d -o <user> -g <user> -m 750 /opt/secretbot`.
3. Файл секретів на хості (не в git): `/opt/secretbot/secretbot.env` за зразком `deploy/secretbot.env.example`, `chmod 600`. `BOT_TOKEN` — окремий навчальний бот від @BotFather (не бойовий), `MASTER_SECRET_KEY` — `openssl rand -hex 32`.
4. Self-hosted runner: Settings → Actions → Runners → New self-hosted runner (Linux, x64). Мітка `secretbot-deploy`. Запуск як служба (`sudo ./svc.sh install && sudo ./svc.sh start`) від звичайного користувача з групою `docker`. Токен реєстрації одноразовий і діє коротко; його не зберігають у файлах і не передають іншим.
5. Захист: репозиторій публічний, тому *Require approval for all outside collaborators*, environment `production` із Required reviewers і лише гілкою `main`; жоден workflow, крім `deploy.yml`, не використовує цей runner.
6. Мережа: потрібна лише вихідна до `github.com`, `ghcr.io`, `api.telegram.org`.
7. Після першого успішного deploy: `docker ps`, `docker exec secretbot /bot -version`, у Telegram — `/new` → `/get` (ручний smoke).
8. WSL2 зупиняє віртуальну машину, коли немає запущених процесів і відкритих терміналів; під час deploy і захисту тримайте вікно Ubuntu відкритим.

Університетські чи чужі сервери не використовуються.

9. Версія 2 (ЛР12): другий образ для перевірки відновлення за digest.
