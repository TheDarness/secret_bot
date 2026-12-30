# Наскрізні тести: збирається справжній бінарник бота, запускається окремим процесом
# з локальним fake-Telegram (internal/fakegram). Токен і ключ генеруються синтетичні.
# Результат: out/e2e.json. Процеси й тимчасові каталоги прибирає сам тест.
. "$PSScriptRoot\common.ps1"
Assert-Go

$code = Invoke-GoTest 'e2e.json' @('test', '-tags', 'e2e', '-count=1', '-timeout', '180s', '-json', './e2e')
if ($code -ne 0) { Write-Host 'E2E: НЕВДАЧА (деталі в out/e2e.json)'; exit 1 }
Write-Host 'E2E: пройдено'
exit 0
