param(
    [ValidatePattern('^[a-zA-Z0-9][a-zA-Z0-9._-]*\.exe$')]
    [string]$OutputName = 'shareport-lite.exe',
    [ValidatePattern('^\d+\.\d+\.\d+$')]
    [string]$Version,
    [switch]$WindowsGUI
)

$ErrorActionPreference = 'Stop'
$appRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$releaseVersion = $null
if ($WindowsGUI -or $Version) {
    $releaseVersion = & (Join-Path $PSScriptRoot 'read-version.ps1') $Version
}
$previousToolchain = $env:GOTOOLCHAIN
$previousCGO = $env:CGO_ENABLED
$previousGOOS = $env:GOOS
$previousGOARCH = $env:GOARCH

function AssertStep([string]$Name) {
    if ($LASTEXITCODE -ne 0) {
        throw "$Name failed with exit code $LASTEXITCODE"
    }
}

Push-Location -LiteralPath $appRoot
try {
    $env:GOTOOLCHAIN = 'go1.27.4'
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'

    npm --prefix web ci --no-audit --no-fund
    AssertStep 'npm ci'
    npm --prefix web run check
    AssertStep 'web type check'
    npm --prefix web run build
    AssertStep 'web build'
    go test -mod=readonly ./...
    AssertStep 'Go tests'

    $outputDir = Join-Path $appRoot 'out'
    New-Item -ItemType Directory -Force -Path $outputDir | Out-Null
    $appBinary = Join-Path $outputDir $OutputName
    $linkerFlags = @()
    if ($releaseVersion) { $linkerFlags += "-X shareportlite/internal/workbench.ReleaseVersion=$releaseVersion" }
    if ($WindowsGUI) { $linkerFlags += '-H windowsgui' }
    $goBuildArgs = @('build', '-mod=readonly', '-trimpath', '-o', $appBinary)
    if ($linkerFlags.Count -gt 0) { $goBuildArgs += @('-ldflags', ($linkerFlags -join ' ')) }
    go @goBuildArgs ./cmd/shareport-lite
    AssertStep 'Windows build'
    Get-Item -LiteralPath $appBinary | Select-Object FullName, Length
}
finally {
    $env:GOTOOLCHAIN = $previousToolchain
    $env:CGO_ENABLED = $previousCGO
    $env:GOOS = $previousGOOS
    $env:GOARCH = $previousGOARCH
    Pop-Location
}
