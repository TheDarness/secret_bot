# Обмежений навантажувальний експеримент (NFR-05). Ціль — ЛИШЕ локальна:
#   service: SecretService у процесі генератора;
#   bot:     справжній процес бота + локальний fake-Telegram.
# Спочатку короткий пробний запуск, потім $Runs однакових основних вимірів.
# Результати: out/load-<mode>-<n>.json (+ .csv із сирими вимірами).
param(
    [ValidateSet('service', 'bot')][string]$Mode = 'service',
    [ValidateRange(1, 200)][int]$Workers = 50,
    [ValidateRange(1, 60)][int]$DurationSec = 10,      # жорстка межа: не довше 60 с на вимір
    [ValidateRange(1, 5)][int]$Runs = 3,
    [double]$MaxP95Ms = 50                              # поріг визначається ДО запуску (NFR-05)
)
. "$PSScriptRoot\common.ps1"
Assert-Go
$rev = Get-Revision

$bin = Join-Path $Out 'bin'
New-Item -ItemType Directory -Force -Path $bin | Out-Null
$ext = ''
if ($env:OS -eq 'Windows_NT') { $ext = '.exe' }
$lt  = Join-Path $bin "loadtest$ext"
$bot = Join-Path $bin "bot$ext"
go build -o $lt ./cmd/loadtest
if ($LASTEXITCODE -ne 0) { exit 1 }
go build -o $bot ./cmd/bot
if ($LASTEXITCODE -ne 0) { exit 1 }

Write-Host "Ціль: локальна. Режим=$Mode, користувачів=$Workers, тривалість=${DurationSec}с, поріг p95=${MaxP95Ms}мс, ревізія=$rev"

function Invoke-Load($label, $dur, $workers) {
    $a = @('-mode', $Mode, '-workers', $workers, '-duration', "${dur}s", '-label', $label,
           '-rev', $rev, '-max-p95-ms', $MaxP95Ms,
           '-out', (Join-Path $Out "load-$Mode-$label.json"),
           '-raw', (Join-Path $Out "load-$Mode-$label.csv"))
    if ($Mode -eq 'bot') { $a += @('-bot', $bot) }
    & $lt @a | Out-Null
    return $LASTEXITCODE
}

# 1. Пробний запуск: ціль досяжна, правильність перевіряється, обмеження працюють.
$trialWorkers = [Math]::Min($Workers, 5)
if ((Invoke-Load 'trial' 2 $trialWorkers) -ne 0) {
    Write-Host 'ПРОБНИЙ ЗАПУСК НЕ ПРОЙДЕНО: основні виміри не виконуються'
    exit 1
}
Write-Host 'Пробний запуск: ок'

# 2. Основні виміри (еквівалентні повтори). Зберігаються ВСІ, невдалі теж.
$failed = 0
for ($i = 1; $i -le $Runs; $i++) {
    $c = Invoke-Load "run$i" $DurationSec $Workers
    if ($c -ne 0) { $failed++; Write-Host "Вимір $i : критерій НЕ виконано (код $c)" }
    else { Write-Host "Вимір $i : критерій виконано" }
}
if ($failed -gt 0) { exit 1 }
exit 0
