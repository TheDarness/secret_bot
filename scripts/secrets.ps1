# Пошук секретів (gitleaks) у робочому каталозі. Окремий контроль, не SAST.
# Вузькі винятки — у файлі .gitleaksignore (кожен із обґрунтуванням у docs/security/suppressions.md).
# Звіт: out/security/secrets-<Label>.json. Код 0 — витоків немає; 1 — є; 2 — немає інструмента.
param([string]$Label = 'run')
. "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Continue'
if (-not (Get-Command gitleaks -ErrorAction SilentlyContinue)) { Write-Host 'gitleaks не знайдено'; exit 2 }
$sec = Join-Path $Out 'security'
New-Item -ItemType Directory -Force -Path $sec | Out-Null
gitleaks detect --no-git --source . --redact --report-format json --report-path "$sec/secrets-$Label.json" --gitleaks-ignore-path .gitleaksignore
exit $LASTEXITCODE
