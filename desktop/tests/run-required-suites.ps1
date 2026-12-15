# Required desktop UI suites (U6, docs/roadmap.md §13) - Windows runner.
#
# Same contract as run-required-suites.sh: run every required suite directly,
# fail on nonzero exit, mandatory SKIP, or unexpected QML warnings; missing
# Layer-C binaries are a harness failure, never a skip.
#
# Usage:
#   powershell -File desktop\tests\run-required-suites.ps1 -BuildDir <dir> [-Suites a,b,c] [-SkipGoFixtures]

param(
    [Parameter(Mandatory = $true)][string]$BuildDir,
    [string[]]$Suites = @(),
    [switch]$SkipGoFixtures
)

$ErrorActionPreference = 'Stop'

if (-not (Test-Path $BuildDir)) {
    Write-Error "usage: run-required-suites.ps1 -BuildDir <build-dir>"
    exit 2
}
$BuildDir = (Resolve-Path $BuildDir).Path
# Multi-config generators (the default Visual Studio generator on Windows)
# place the suite binaries under a per-config subdirectory; single-config
# builds keep them at the BuildDir root. Logs and Go fixtures always live at
# the BuildDir root.
$BinDir = $BuildDir
if (-not (Test-Path (Join-Path $BuildDir 'real-core-client-test.exe')) -and
    (Test-Path (Join-Path $BuildDir 'Release\real-core-client-test.exe'))) {
    $BinDir = Join-Path $BuildDir 'Release'
}
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$ArtifactDir = Join-Path $BuildDir 'required-suite-logs'
New-Item -ItemType Directory -Force -Path $ArtifactDir | Out-Null

$env:QT_QPA_PLATFORM = 'offscreen'
$env:QT_QUICK_BACKEND = 'software'

if (-not $SkipGoFixtures) {
    Write-Host '== building Go fixtures (core, fake toad and native interfaces)'
    $fixtures = Join-Path $BuildDir 'fixtures'
    New-Item -ItemType Directory -Force -Path $fixtures | Out-Null
    $coreBin = Join-Path $fixtures 'kikimora-core.exe'
    $toadBin = Join-Path $fixtures 'kikimora-fake-toad.exe'
    $interfacesBin = Join-Path $fixtures 'fixture-interfaces.exe'
    Push-Location (Join-Path $RepoRoot 'toad')
    try {
        go build -o $coreBin ./cmd/kikimora-core
        if ($LASTEXITCODE -ne 0) { throw "go build kikimora-core failed" }
        go build -o $toadBin ./internal/control/testhelper
        if ($LASTEXITCODE -ne 0) { throw "go build fake-toad failed" }
        go build -o $interfacesBin ./internal/control/testhelper/fixture-interfaces
        if ($LASTEXITCODE -ne 0) { throw "go build interface fixture failed" }
    }
    finally {
        Pop-Location
    }
    $env:KIKIMORA_CORE_BINARY = $coreBin
    $env:KIKIMORA_FAKE_TOAD_BINARY = $toadBin
    $env:KIKIMORA_FIXTURE_INTERFACES_BINARY = $interfacesBin
    $wintun = Join-Path $fixtures 'wintun.dll'
    if (-not (Test-Path $wintun)) {
        $sources = @($env:KIKIMORA_WINTUN_DLL,
            (Join-Path $RepoRoot 'packaging/windows/files/wintun/wintun.dll'),
            'C:/Program Files/Kikimora/wintun.dll')
        $source = $sources | Where-Object { $_ -and (Test-Path $_ -PathType Leaf) } | Select-Object -First 1
        if (-not $source) { throw 'Wintun fixture DLL missing; set KIKIMORA_WINTUN_DLL' }
        Copy-Item -LiteralPath $source -Destination $wintun
    }
}

$WarningPatterns = @(
    'ReferenceError', 'TypeError', 'Binding loop',
    'QQmlApplicationEngine failed',
    'QQuickStyle::setStyle\(\) must be called',
    'Unable to assign', 'Cannot assign', 'required property'
)

$failures = 0
$mandatorySkips = 0
$summary = @()

function Run-Required([string]$name) {
    $binary = Join-Path $BinDir "$name.exe"
    $log = Join-Path $ArtifactDir "$name.log"
    if (-not (Test-Path $binary)) {
        Write-Host "HARNESS FAILURE: required suite binary is missing: $binary" -ForegroundColor Red
        return 2
    }
    Write-Host "== $name"
    # The MSVC-built suite exes on the runner emit nothing through their
    # stdout/stderr handles (real runtimes, exit 0, zero bytes — verified
    # through pipe capture AND Start-Process file redirection), so the
    # results are taken from QtTest's own -o file writer, which is produced
    # inside the process and independent of the console handles.
    $errLog = Join-Path $ArtifactDir "$name.err.log"
    Remove-Item $log, $errLog -Force -ErrorAction SilentlyContinue
    $proc = Start-Process -FilePath $binary -NoNewWindow -Wait -PassThru `
        -ArgumentList @("-o", "`"$log`",txt") `
        -RedirectStandardOutput $errLog
    $rc = $proc.ExitCode
    if (Test-Path $log) { Get-Content $log | ForEach-Object { Write-Host $_ } }
    if ((Test-Path $errLog) -and ((Get-Item $errLog).Length -gt 0)) {
        Get-Content $errLog | ForEach-Object { Write-Host $_ }
        Get-Content $errLog | Add-Content -Path $log
    }
    Remove-Item $errLog -Force -ErrorAction SilentlyContinue
    if ($rc -ne 0) {
        Write-Host "${name}: exit $rc" -ForegroundColor Red
        return $rc
    }
    # Evidence contract (08d1-current-state-audit-2026-11-12): a passing exit
    # code proves nothing on its own — the run must produce real QtTest
    # output. A missing Totals line or an empty executed count fails the
    # gate; that is what kept nine zero-byte windows logs "green" on
    # 43122920038.
    $totalsLine = Select-String -Path $log -Pattern '^Totals: (\d+) passed, (\d+) failed, (\d+) skipped' -ErrorAction SilentlyContinue | Select-Object -Last 1
    if (-not $totalsLine) {
        Write-Host "HARNESS FAILURE: ${name} produced no QtTest totals; refusing to count it as evidence" -ForegroundColor Red
        return 3
    }
    $passedCount = [int]$totalsLine.Matches[0].Groups[1].Value
    $failedCount = [int]$totalsLine.Matches[0].Groups[2].Value
    $skippedCount = [int]$totalsLine.Matches[0].Groups[3].Value
    if ($passedCount + $failedCount -le 0) {
        Write-Host "HARNESS FAILURE: ${name} executed no tests (Totals: ${passedCount} passed, ${failedCount} failed)" -ForegroundColor Red
        return 3
    }
    if ($failedCount -gt 0) {
        Write-Host "${name}: ${failedCount} failed test function(s)" -ForegroundColor Red
        return 1
    }
    $skipHit = Select-String -Path $log -Pattern '^\s*SKIP\s*:' -ErrorAction SilentlyContinue
    if ($skipHit) {
        Write-Host "${name}: mandatory QtTest skip" -ForegroundColor Red
        $script:mandatorySkips++
        return 1
    }
    foreach ($pattern in $WarningPatterns) {
        $hit = Select-String -Path $log -Pattern $pattern -ErrorAction SilentlyContinue
        if ($hit) {
            Write-Host "${name}: unexpected QML warning ($pattern)" -ForegroundColor Red
            return 1
        }
    }
    return 0
}

$layerA = @('real-core-client-test', 'role-list-model-test', 'system-theme-test')
$layerB = @('ui-behavior-test', 'ui-accessibility-test', 'tray-menu-test')
$layerC = @('real-core-e2e-test', 'real-core-ui-test', 'real-core-matrix-test', 'tray-live-test', 'core-semantic-contract-test')

$all = $layerA + $layerB + $layerC
if ($Suites.Count -gt 0) { $all = $Suites }

foreach ($suite in $all) {
    $rc = Run-Required $suite
    if ($rc -ne 0) { $failures++ }
    $totals = '<no log>'
    $log = Join-Path $ArtifactDir "$suite.log"
    if (Test-Path $log) {
        $line = (Select-String -Path $log -Pattern '^Totals:' | Select-Object -Last 1)
        if ($line) { $totals = $line.Line }
    }
    $summary += ('{0,-26} {1}' -f $suite, $totals)
}

Write-Host ''
Write-Host '== required-suite summary'
$summary | ForEach-Object { Write-Host $_ }

if ($failures -gt 0 -or $mandatorySkips -gt 0) {
    Write-Host "REQUIRED SUITES FAILED: failures=$failures mandatorySkips=$mandatorySkips" -ForegroundColor Red
    exit 1
}
Write-Host 'required suites: all green, zero mandatory skips' -ForegroundColor Green
exit 0
