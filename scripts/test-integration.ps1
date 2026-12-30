# Інтеграційні тести: шлюз бота + реальні service/storage/crypto/ratelimit
# і HTTP-клієнт Bot API проти локального httptest-сервера. Telegram не використовується.
# Результат: out/integration.json
param([switch]$Race)
. "$PSScriptRoot\common.ps1"
Assert-Go

$goArgs = @('test', '-count=1', '-timeout', '120s', '-json', "-coverprofile=$Out/cover-integration.out")
if ($Race) { $goArgs += '-race' }
$goArgs += './internal/telegram'
$code = Invoke-GoTest 'integration.json' $goArgs
if (Test-Path "$Out/cover-integration.out") {
    go tool cover -func="$Out/cover-integration.out" | Out-File -FilePath "$Out/coverage-integration.txt" -Encoding utf8
}
if ($code -ne 0) { Write-Host 'ІНТЕГРАЦІЙНІ ТЕСТИ: НЕВДАЧА (деталі в out/integration.json)'; exit 1 }
Write-Host 'ІНТЕГРАЦІЙНІ ТЕСТИ: пройдено'
exit 0
