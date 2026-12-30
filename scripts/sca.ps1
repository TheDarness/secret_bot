# SCA: відомі вразливості залежностей і стандартної бібліотеки (govulncheck). Потребує мережі до vuln.go.dev.
# Звіт: out/security/sca-<Label>.txt. Код 0 — вразливостей немає; 3 — є; 2 — немає інструмента або бази.
param([string]$Label = 'run')
. "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Continue'
Assert-Go
if (-not (Get-Command govulncheck -ErrorAction SilentlyContinue)) {
    Write-Host 'govulncheck не знайдено. Встановлення: go install golang.org/x/vuln/cmd/govulncheck@latest'
    exit 2
}
$sec = Join-Path $Out 'security'
New-Item -ItemType Directory -Force -Path $sec | Out-Null
go list -m all | Out-File -FilePath (Join-Path $sec "sca-modules-$Label.txt") -Encoding utf8
govulncheck ./... 2>&1 | Tee-Object -FilePath (Join-Path $sec "sca-$Label.txt")
if ($LASTEXITCODE -ne 0) { exit 3 }
exit 0
