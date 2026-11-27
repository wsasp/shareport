param([string]$ExpectedVersion)

$ErrorActionPreference = 'Stop'
$versionFile = Join-Path $PSScriptRoot '..\VERSION'
$version = [IO.File]::ReadAllText($versionFile).Trim()
if ($version -notmatch '\A[0-9]+\.[0-9]+\.[0-9]+\z') {
    throw 'VERSION must contain a version in X.Y.Z format.'
}
if ($ExpectedVersion -and $ExpectedVersion -cne $version) {
    throw "Requested version $ExpectedVersion does not match VERSION ($version)."
}
$version
