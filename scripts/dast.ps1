# DAST для бота без HTTP: збирає бінарник бота, запускає раннер сценаріїв безпеки проти
# реального процесу з локальним fake-Telegram (Telegram не використовується).
# Звіт: out/security/dast-<Label>.json. Код 0 — немає невдалих сценаріїв і охоплено всі «маршрути».
param([string]$Label = 'run', [string]$Only = '')
. "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Continue'
Assert-Go
$sec = Join-Path $Out 'security'
$bin = Join-Path $sec 'bin'
New-Item -ItemType Directory -Force -Path $bin | Out-Null
$ext = ''
if ($env:OS -eq 'Windows_NT') { $ext = '.exe' }
$bot = Join-Path $bin "bot$ext"
$run = Join-Path $bin "dastrunner$ext"
go build -o $bot ./cmd/bot;        if ($LASTEXITCODE -ne 0) { exit 2 }
go build -o $run ./cmd/dastrunner; if ($LASTEXITCODE -ne 0) { exit 2 }
$a = @('-bot', $bot, '-label', $Label, '-rev', (Get-Revision), '-out', (Join-Path $sec "dast-$Label.json"))
if ($Only) { $a += @('-only', $Only) }
& $run @a
exit $LASTEXITCODE
