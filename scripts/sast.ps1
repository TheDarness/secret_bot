# SAST (gosec) для всього Go-коду застосунку й допоміжних інструментів. Неінтерактивний запуск.
# Результати: out/security/sast-<Label>.json|.sarif|.html та sast-<Label>.log
# Код завершення: 0 — відкритих знахідок немає і охоплення підтверджено; 1 — є знахідки або охоплення
# не збігається з очікуваним; 2 — немає інструмента / помилка аналізу.
param(
    [string]$Label = 'run',
    [switch]$Tests     # додатково сканувати *_test.go (розширений обсяг)
)
. "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Continue'
Assert-Go
$sec = Join-Path $Out 'security'
New-Item -ItemType Directory -Force -Path $sec | Out-Null

if (-not (Get-Command gosec -ErrorAction SilentlyContinue)) {
    Write-Host 'gosec не знайдено. Встановлення: go install github.com/securego/gosec/v2/cmd/gosec@v2.31.0'
    exit 2
}
$ver = (gosec -version 2>&1 | Select-String 'Version').ToString().Trim()
Write-Host "gosec: $ver; ревізія: $(Get-Revision)"

$common = @('-exclude-dir=security/control')   # контрольний навмисно вразливий модуль скануємо окремо (sast-control.ps1)
if ($Tests) { $common += '-tests' }

$json  = Join-Path $sec "sast-$Label.json"
$sarif = Join-Path $sec "sast-$Label.sarif"
$html  = Join-Path $sec "sast-$Label.html"
gosec @common -fmt=json "-out=$json" ./... 2>&1 | Out-File -FilePath (Join-Path $sec "sast-$Label.log") -Encoding utf8
$code = $LASTEXITCODE
gosec @common -fmt=sarif "-out=$sarif" ./... *> $null
gosec @common -fmt=html "-out=$html" ./... *> $null

if (-not (Test-Path $json)) { Write-Host 'gosec не створив звіт'; exit 2 }
$r = Get-Content $json -Raw | ConvertFrom-Json

# Охоплення: кількість оброблених файлів має дорівнювати кількості Go-файлів поточної ОС, яких торкається go list.
$expected = (go list -f '{{range .GoFiles}}{{.}} {{end}}' ./... | ForEach-Object { $_.Trim().Split(' ', [StringSplitOptions]::RemoveEmptyEntries).Count } | Measure-Object -Sum).Sum
if (-not $Tests -and $r.Stats.files -ne $expected) {
    Write-Host "ОХОПЛЕННЯ НЕ ПІДТВЕРДЖЕНО: gosec оброблено файлів $($r.Stats.files), очікувано $expected"
    exit 1
}
$golangErrors = 0
if ($r.'Golang errors') { $golangErrors = @($r.'Golang errors'.PSObject.Properties).Count }
Write-Host "Файлів: $($r.Stats.files) (очікувано $expected); рядків: $($r.Stats.lines); #nosec: $($r.Stats.nosec); знахідок: $($r.Issues.Count); помилок аналізу: $golangErrors"
if ($golangErrors -gt 0) { Write-Host 'ПОМИЛКИ АНАЛІЗУ: перевірку не виконано'; exit 2 }
if ($r.Issues.Count -gt 0) {
    $r.Issues | ForEach-Object { Write-Host ("  {0} {1}:{2} {3}" -f $_.rule_id, $_.file, $_.line, $_.details) }
    exit 1
}
Write-Host 'SAST: відкритих знахідок немає (обсяг підтверджено)'
exit 0
