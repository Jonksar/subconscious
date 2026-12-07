# Install the latest subconscious release on Windows.
#   irm https://github.com/Jonksar/subconscious/releases/latest/download/install.ps1 | iex
# SUBCONSCIOUS_INSTALL_DIR overrides %LOCALAPPDATA%\Programs\subconscious;
# SUBCONSCIOUS_UPDATE_URL overrides the release URL.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$base = $env:SUBCONSCIOUS_UPDATE_URL
if (-not $base) { $base = 'https://github.com/Jonksar/subconscious/releases/latest/download' }
$base = $base.TrimEnd('/')
$dir = $env:SUBCONSCIOUS_INSTALL_DIR
if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\subconscious' }
$dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir)

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "subconscious install: unsupported architecture $env:PROCESSOR_ARCHITECTURE" }
}
$asset = "subconscious-windows-$arch.exe"

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("subconscious-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$asset" -OutFile (Join-Path $tmp $asset)
    Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')
    $want = $null
    foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) {
        $fields = -split $line
        if ($fields.Count -eq 2 -and $fields[1].TrimStart('*') -eq $asset) { $want = $fields[0].ToLower() }
    }
    if (-not $want) { throw "subconscious install: checksums.txt has no entry for $asset" }
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $asset)).Hash.ToLower()
    if ($got -ne $want) { throw "subconscious install: checksum mismatch for ${asset}: got $got, want $want" }

    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    $exe = Join-Path $dir 'subconscious.exe'
    # A running subconscious.exe cannot be overwritten, but it can be renamed aside.
    if (Test-Path $exe) {
        Remove-Item -Force "$exe.old" -ErrorAction SilentlyContinue
        Move-Item -Force $exe "$exe.old"
    }
    Move-Item -Force (Join-Path $tmp $asset) $exe
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$entries = @($userPath -split ';' | Where-Object { $_ })
if ($entries -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', (($entries + $dir) -join ';'), 'User')
    Write-Host "Added $dir to your user PATH. Open a new terminal to use it."
}
$env:Path = "$env:Path;$dir"

Write-Host "Installed subconscious $(& $exe version) to $exe"
$command = ($exe -replace '\\', '/')
Write-Host @"

Add these hooks to $env:USERPROFILE\.claude\settings.json:

{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "\"$command\" hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "\"$command\" hook tool", "timeout": 5}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": "\"$command\" hook session", "timeout": 5}]}]
  }
}

Upgrading: keep your UserPromptSubmit and PostToolUse entries and add only SessionStart if it is missing.

subconscious checks for updates when hooks run, at most once every 24 hours. Set SUBCONSCIOUS_AUTO_UPDATE=off to stop that.
"@
