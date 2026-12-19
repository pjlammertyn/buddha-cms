# Watches *.go files in cmd/ and internal/ and automatically rebuilds/restarts cmd/cms -dev
$ErrorActionPreference = "Stop"

# Load .env.stg into current process environment
if (Test-Path ".env.stg") {
  Get-Content ".env.stg" | ForEach-Object {
    $line = $_.Trim()
    if ($line -and -not $line.StartsWith("#") -and $line.Contains("=")) {
      $parts = $line.Split("=", 2)
      [System.Environment]::SetEnvironmentVariable($parts[0].Trim(), $parts[1].Trim(), "Process")
    }
  }
}

$binPath = Join-Path $env:TEMP "buddha-cms-dev.exe"
$proc = $null

function Get-GoSignature {
  $files = Get-ChildItem -Recurse -Path "cmd", "internal" -Filter "*.go" -ErrorAction SilentlyContinue
  return ($files | Sort-Object FullName | ForEach-Object { "$($_.FullName):$($_.LastWriteTimeUtc.Ticks)" }) -join "|"
}

function Start-CmsServer {
  if ($script:proc -and -not $script:proc.HasExited) {
    Stop-Process -Id $script:proc.Id -Force -ErrorAction SilentlyContinue
    $script:proc.WaitForExit(2000) | Out-Null
  }
  Write-Host "`n[dev-watch] Building cmd/cms..." -ForegroundColor Cyan
  & go build -o $binPath ./cmd/cms
  if ($LASTEXITCODE -ne 0) {
    Write-Host "[dev-watch] Build failed; waiting for next .go save..." -ForegroundColor Red
    return
  }
  Write-Host "[dev-watch] Starting cmd/cms -dev..." -ForegroundColor Green
  $script:proc = Start-Process -FilePath $binPath -ArgumentList "-dev" -NoNewWindow -PassThru
}

try {
  $lastSig = Get-GoSignature
  Start-CmsServer
  while ($true) {
    Start-Sleep -Milliseconds 600
    $sig = Get-GoSignature
    if ($sig -ne $lastSig) {
      $lastSig = $sig
      Write-Host "[dev-watch] Go change detected -> reloading..." -ForegroundColor Yellow
      Start-CmsServer
    }
  }
} finally {
  if ($proc -and -not $proc.HasExited) {
    Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue
  }
}
