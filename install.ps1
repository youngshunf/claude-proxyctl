$ErrorActionPreference = "Stop"

$RepoOwner = if ($env:REPO_OWNER) { $env:REPO_OWNER } else { "youngshunf" }
$RepoName = if ($env:REPO_NAME) { $env:REPO_NAME } else { "claude-proxyctl" }
$RepoRef = if ($env:REPO_REF) { $env:REPO_REF } else { "main" }
$RawBase = if ($env:RAW_BASE) { $env:RAW_BASE } else { "" }

function Get-RawBase {
  if ($RawBase) {
    return $RawBase
  }
  return "https://raw.githubusercontent.com/$RepoOwner/$RepoName/$RepoRef"
}

function Get-Arch {
  $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
  switch ($arch) {
    "x64" { return "amd64" }
    "arm64" { return "arm64" }
    default { throw "Unsupported Windows architecture: $arch" }
  }
}

function Ensure-UserPath {
  param([string]$Dir)
  $current = [Environment]::GetEnvironmentVariable("Path", "User")
  if (-not $current) {
    [Environment]::SetEnvironmentVariable("Path", $Dir, "User")
    return
  }
  $parts = $current.Split(';') | Where-Object { $_ -ne "" }
  if ($parts -contains $Dir) {
    return
  }
  [Environment]::SetEnvironmentVariable("Path", ($current.TrimEnd(';') + ";" + $Dir), "User")
}

$arch = Get-Arch
$rawBase = Get-RawBase
$asset = "claude-proxyctl-windows-$arch.zip"
$tmp = Join-Path $env:TEMP ("claude-proxyctl-" + [guid]::NewGuid().ToString("N"))
$installDir = Join-Path $env:LOCALAPPDATA "Programs\claude-proxyctl"
$binaryPath = Join-Path $installDir "claude-proxyctl.exe"
$daemonPath = Join-Path $installDir "claude-proxyd.exe"
$zipPath = Join-Path $tmp $asset

New-Item -ItemType Directory -Force -Path $tmp | Out-Null
try {
  Write-Host "Downloading $asset ..."
  Invoke-WebRequest -Uri "$rawBase/dist/$asset" -OutFile $zipPath

  New-Item -ItemType Directory -Force -Path $installDir | Out-Null
  Expand-Archive -Path $zipPath -DestinationPath $tmp -Force
  Copy-Item -Force (Join-Path $tmp "claude-proxyctl.exe") $binaryPath
  Copy-Item -Force (Join-Path $tmp "claude-proxyd.exe") $daemonPath

  Ensure-UserPath -Dir $installDir

  Write-Host "Installed claude-proxyctl to $binaryPath"
  Write-Host "Installed claude-proxyd to $daemonPath"
  & $binaryPath detect

  if ($args.Count -gt 0) {
    & $binaryPath @args
  }
}
finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
