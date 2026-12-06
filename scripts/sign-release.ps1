# Signs and publishes a RenderRanch release that the workflow left as a draft.
# Run it with Windows PowerShell 5.1 (powershell.exe): the Credential Manager API it uses is not in pwsh.
#
#   powershell -File scripts\sign-release.ps1 v1.2.1
#
# The ed25519 seed (64 hex characters) is read from .secrets/release-signing-seed.txt
# in this repo (git-ignored, never committed), or else from Windows Credential
# Manager (PasswordVault resource "RenderRanch-Release-Signing"). It reaches
# tools/sign on stdin only and is never shown. Installed copies refuse a release without a valid
# SHA256SUMS.txt.sig, so nothing is published until this runs.
param([Parameter(Mandatory = $true)][string]$Tag)
$ErrorActionPreference = 'Stop'
if ($Tag -notmatch '^v\d+\.\d+\.\d+$') { throw "tag must look like v1.2.3" }
$repo = 'mayerwin/RenderRanch'
$work = Join-Path $env:TEMP ("rr-sign-" + [guid]::NewGuid())
New-Item -ItemType Directory $work | Out-Null
try {
    gh release download $Tag --repo $repo --pattern SHA256SUMS.txt --dir $work
    if ($LASTEXITCODE -ne 0) { throw "cannot download SHA256SUMS.txt of $Tag" }
    $sums = Join-Path $work 'SHA256SUMS.txt'
    Get-Content $sums
    $exe = Join-Path $work 'sign.exe'
    Push-Location (Split-Path $PSScriptRoot)
    go build -o $exe ./tools/sign
    $built = $LASTEXITCODE
    Pop-Location
    if ($built -ne 0) { throw "cannot build tools/sign" }
    $seedFile = Join-Path (Split-Path $PSScriptRoot) '.secrets/release-signing-seed.txt'
    if (Test-Path $seedFile) {
        $cred = New-Object PSObject -Property @{ Password = ([System.IO.File]::ReadAllText($seedFile)).Trim() }
    } else {
        [void][Windows.Security.Credentials.PasswordVault, Windows.Security.Credentials, ContentType = WindowsRuntime]
        $cred = (New-Object Windows.Security.Credentials.PasswordVault).Retrieve('RenderRanch-Release-Signing', 'ed25519-seed')
        $cred.RetrievePassword()
    }
    $psi = New-Object System.Diagnostics.ProcessStartInfo $exe, ($Tag + ' "' + $sums + '"')
    $psi.RedirectStandardInput = $true; $psi.UseShellExecute = $false
    $p = [System.Diagnostics.Process]::Start($psi)
    $p.StandardInput.WriteLine($cred.Password); $p.StandardInput.Close(); $p.WaitForExit()
    $cred = $null
    if ($p.ExitCode -ne 0) { throw "signing failed" }
    gh release upload $Tag "$sums.sig" --repo $repo --clobber
    if ($LASTEXITCODE -ne 0) { throw "upload of the signature failed" }
    gh release edit $Tag --repo $repo --draft=false --latest
    if ($LASTEXITCODE -ne 0) { throw "publishing the release failed" }
    Write-Output "published $Tag (signed)"
} finally {
    Remove-Item -Recurse -Force $work
}
