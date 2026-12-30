# Модульні тести + gofmt + go vet + покриття. Не потребує мережі та токенів.
# Результати: out/unit.json (go test -json), out/cover.out, out/coverage.txt, out/coverage.html
param([switch]$Race)   # -Race потребує gcc (cgo); якщо недоступно, запуск завершується помилкою
. "$PSScriptRoot\common.ps1"
Assert-Go

$unformatted = gofmt -l .
if ($unformatted) { Write-Host "gofmt: неформатовані файли:`n$unformatted"; exit 1 }
go vet ./...
if ($LASTEXITCODE -ne 0) { exit 1 }

$goArgs = @('test', '-count=1', '-timeout', '120s', '-json', "-coverprofile=$Out/cover.out")
if ($Race) { $goArgs += '-race' }
# пакет telegram (шлюз + fake API) — інтеграційний рівень, його запускає test-integration.ps1
$pkgs = go list ./internal/... | Where-Object { $_ -notmatch '/(telegram|fakegram)$' }
$goArgs += $pkgs
$code = Invoke-GoTest 'unit.json' $goArgs

if (Test-Path "$Out/cover.out") {
    go tool cover -func="$Out/cover.out" | Out-File -FilePath "$Out/coverage.txt" -Encoding utf8
    go tool cover -html="$Out/cover.out" -o "$Out/coverage.html"
    Get-Content "$Out/coverage.txt" | Select-Object -Last 1
}
if ($code -ne 0) { Write-Host 'МОДУЛЬНІ ТЕСТИ: НЕВДАЧА (деталі в out/unit.json)'; exit 1 }
Write-Host 'МОДУЛЬНІ ТЕСТИ: пройдено'
exit 0
