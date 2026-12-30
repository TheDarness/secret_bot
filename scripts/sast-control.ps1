# Контрольний приклад: окремий навмисно вразливий модуль security/control.
# Доводить, що gosec у цьому середовищі здатний знаходити проблеми (потрібно для висновку «нуль знахідок»).
# Звіт: out/security/sast-control.json. Код 0 — спрацювали G404, G204 і G306; 1 — ні.
. "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Continue'
Assert-Go
if (-not (Get-Command gosec -ErrorAction SilentlyContinue)) { Write-Host 'gosec не знайдено'; exit 2 }
$sec = Join-Path $Out 'security'
New-Item -ItemType Directory -Force -Path $sec | Out-Null
$json = Join-Path $sec 'sast-control.json'
Push-Location (Join-Path $Root 'security\control')
try { gosec -fmt=json "-out=$json" ./... *> $null } finally { Pop-Location }
$rules = (Get-Content $json -Raw | ConvertFrom-Json).Issues | ForEach-Object { $_.rule_id }
$missing = @('G404', 'G204', 'G306') | Where-Object { $rules -notcontains $_ }
if ($missing) { Write-Host "Контрольні правила не спрацювали: $($missing -join ', ')"; exit 1 }
Write-Host 'Контрольний приклад: G404, G204, G306 виявлено — сканер працездатний'
exit 0
