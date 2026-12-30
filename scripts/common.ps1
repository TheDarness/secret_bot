# Спільні допоміжні функції. Підключається як:  . "$PSScriptRoot\common.ps1"
$ErrorActionPreference = 'Stop'
$Root = Split-Path -Parent $PSScriptRoot
Set-Location $Root
$Out = Join-Path $Root 'out'
New-Item -ItemType Directory -Force -Path $Out | Out-Null

function Assert-Go {
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Error 'go не знайдено в PATH: встановіть Go (див. docs/TESTING.md)'
        exit 2
    }
    Write-Host ("Go: " + (go version))
}

function Get-Revision {
    $rev = 'unknown'
    if (Get-Command git -ErrorAction SilentlyContinue) {
        $r = git rev-parse --short HEAD 2>$null
        if ($LASTEXITCODE -eq 0 -and $r) { $rev = $r.Trim() }
    }
    return $rev
}

# Виконує go test, зберігає машинозчитуваний JSON, повертає код завершення go.
function Invoke-GoTest {
    param([string]$JsonFile, [string[]]$GoArgs)
    $path = Join-Path $Out $JsonFile
    go @GoArgs 2>&1 | Out-File -FilePath $path -Encoding utf8
    return $LASTEXITCODE
}
