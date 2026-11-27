param(
    [ValidatePattern('^\d+\.\d+\.\d+$')]
    [string]$Version,
    [string]$InnoCompiler = $env:SHAREPORT_ISCC
)

$ErrorActionPreference = 'Stop'
$appRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$releaseVersion = & (Join-Path $PSScriptRoot 'read-version.ps1') $Version
if (-not $InnoCompiler) {
    $onPath = Get-Command ISCC.exe -ErrorAction SilentlyContinue
    $localCompiler = Join-Path $appRoot '.tools\inno-6.7.4\ISCC.exe'
    if ($onPath) {
        $InnoCompiler = $onPath.Source
    } elseif (Test-Path -LiteralPath $localCompiler -PathType Leaf) {
        $InnoCompiler = $localCompiler
    } else {
        $InnoCompiler = Join-Path ${env:ProgramFiles(x86)} 'Inno Setup 6\ISCC.exe'
    }
}
if (-not (Test-Path -LiteralPath $InnoCompiler -PathType Leaf)) {
    throw '需要 Inno Setup 6.7.4 的 ISCC.exe。请用 -InnoCompiler 指定编译器路径。'
}
$compiler = Get-Item -LiteralPath $InnoCompiler

$outputDir = Join-Path $appRoot 'out'
$installerName = "shareport-lite-$releaseVersion-win-x64-setup"
$setupFile = Join-Path $outputDir ($installerName + '.exe')
& (Join-Path $PSScriptRoot 'build.ps1') -OutputName 'shareport-lite-installable.exe' -Version $releaseVersion -WindowsGUI
$staging = Join-Path $outputDir 'installer-staging'
New-Item -ItemType Directory -Force -Path $staging | Out-Null
$binary = Join-Path $staging 'shareport-lite.exe'
Copy-Item -LiteralPath (Join-Path $outputDir 'shareport-lite-installable.exe') -Destination $binary -Force
$scriptFile = Join-Path $appRoot 'installer\shareport-lite.iss'
& $compiler.FullName "/DAppVersion=$releaseVersion" "/DAppBinary=$binary" "/O$outputDir" "/F$installerName" $scriptFile
if ($LASTEXITCODE -ne 0) { throw "Inno Setup failed with exit code $LASTEXITCODE" }
$hash = (Get-FileHash -LiteralPath $setupFile -Algorithm SHA256).Hash.ToLowerInvariant()
Set-Content -LiteralPath ($setupFile + '.sha256') -Value "$hash  $installerName.exe" -Encoding ascii
Get-Item -LiteralPath $setupFile, ($setupFile + '.sha256') | Select-Object FullName, Length
