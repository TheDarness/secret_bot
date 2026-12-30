# Швидкі набори для змін коду: unit + integration + e2e. Навантаження НЕ входить (запускайте test-load.ps1 окремо).
param([switch]$Race)
$ErrorActionPreference = 'Continue'
$bad = 0
foreach ($s in 'test-unit.ps1', 'test-integration.ps1', 'test-e2e.ps1') {
    if ($Race -and $s -ne 'test-e2e.ps1') { & "$PSScriptRoot\$s" -Race } else { & "$PSScriptRoot\$s" }
    if ($LASTEXITCODE -ne 0) { $bad++ }
}
if ($bad -gt 0) { Write-Host "Невдалих наборів: $bad"; exit 1 }
Write-Host 'Усі швидкі набори пройдено'
exit 0
