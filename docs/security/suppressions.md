# Реєстр придушень та винятків (ЛР №11)

Кожен виняток вузький: одне місце, одне правило, посилання на запис реєстру знахідок у звіті.
Цілі категорії правил і каталоги з коду для нульового лічильника не вимикалися.

| ID реєстру | Засіб, правило | Місце | Обґрунтування (хибне спрацювання / не застосовується) | Перевірка |
|---|---|---|---|---|
| SAST-01 | gosec G101 | internal/telegram/gateway.go, константа `msgAskSecret` | Назва містить слово «secret»; значення — текст підказки користувачу, облікових даних немає. | огляд коду; значення виводиться як звичайне повідомлення |
| SAST-02 | gosec G304 | internal/config/config.go, `os.Open(path)` у `LoadDotEnv` | Єдиний виклик у продуктовому коді — `config.LoadDotEnv(".env")` із літералом; шлях не залежить від користувацького вводу чи мережі. | `grep -rn LoadDotEnv` (виклики лише в cmd/bot та тестах) |
| SAST-06 | gosec G101 | cmd/dastrunner/main.go, константа `token` | Синтетичний токен для локального fake-сервера; сервер приймає лише його. | огляд коду |
| SAST-07 | gosec G304 | cmd/dastrunner/main.go, `os.ReadFile(path)` у `sha` | Шлях до бінарника бота задає оператор прапорцем `-bot`; локальний інструмент, не мережевий вхід. | огляд коду |
| SECRET-01 | gitleaks generic-api-key | .env.example:4 (`.gitleaksignore`) | Значення `replace_with_64_hex_chars` — заглушка, не ключ. | тест `TestEnvExampleContainsOnlyUnusablePlaceholders`: значення з .env.example не утворюють валідної конфігурації |
| SCOPE-01 | gosec `-exclude-dir` | security/control | Контрольний навмисно вразливий модуль; сканується окремо (`scripts/sast-control.ps1`), у застосунок не входить. | `scripts/sast-control.ps1` доводить, що він виявляє G404, G204, G306 |

Перелік мають збігатися з `grep -rn "#nosec" --include=*.go .` та `.gitleaksignore`.
