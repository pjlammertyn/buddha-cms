<#
.SYNOPSIS
    Downloads, starts, tests, and stops a low-RAM local LLM server (Ollama, Podman+Ollama, or llama.cpp)
    for local dev testing with cmd/bot (http://127.0.0.1:11434/v1/chat/completions).

.EXAMPLE
    .\scripts\run-llm.ps1 -Test
    # Starts Ollama with gemma3:4b on 127.0.0.1:11434 and runs a live smoke test (LLM + cmd/bot if running)

.EXAMPLE
    .\scripts\run-llm.ps1 -Engine podman -Model qwen2.5:3b -Test
    # Runs Ollama in a resource-capped Podman container (4 GB RAM, 2 CPUs) and tests it

.EXAMPLE
    .\scripts\run-llm.ps1 -Engine llamacpp -Test
    # Installs llama.cpp via winget, downloads Qwen2.5-3B-Instruct Q4_K_M GGUF, starts llama-server in background, and tests it

.EXAMPLE
    .\scripts\run-llm.ps1 -Engine podman -Stop
    # Stops the local dev LLM container/process
#>

[CmdletBinding()]
param(
    [ValidateSet("ollama", "podman", "llamacpp")]
    [string]$Engine = "ollama",

    [string]$Model = "qwen2.5:7b",

    [int]$Port = 11434,

    [string]$BotUrl = "http://127.0.0.1:8083",

    [string]$MemoryLimit = "7g",

    [string]$CpuLimit = "2",

    [string]$ModelsDir = "$PSScriptRoot\..\.llm-models",

    [switch]$Test,

    [switch]$Stop
)

$ErrorActionPreference = "Stop"

$ContainerName = "cms-llm-dev"
$VolumeName = "cms-ollama-models"
$PidFile = Join-Path $ModelsDir "llama-server.pid"
$BaseUrl = "http://127.0.0.1:$Port"

function Test-CommandExists {
    param([string]$Name)
    return [bool](Get-Command $Name -ErrorAction SilentlyContinue)
}

function Wait-HttpReady {
    param([string]$Url, [int]$TimeoutSeconds = 30)
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    while ((Get-Date) -lt $deadline) {
        try {
            $resp = Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 2
            if ($resp.StatusCode -ge 200 -and $resp.StatusCode -lt 500) {
                return $true
            }
        } catch {
            Start-Sleep -Milliseconds 500
        }
    }
    return $false
}

function Test-OllamaModelInstalled {
    param([string]$ApiBase, [string]$ModelName)
    try {
        $tags = Invoke-RestMethod -Uri "$ApiBase/api/tags" -Method Get -TimeoutSec 5
        if (-not $tags.models) { return $false }
        $want = if ($ModelName -match ":") { $ModelName } else { "${ModelName}:latest" }
        foreach ($m in $tags.models) {
            if ($m.name -eq $ModelName -or $m.name -eq $want) {
                return $true
            }
        }
    } catch {
        return $false
    }
    return $false
}

function Invoke-SmokeTest {
    param([string]$ApiBase, [string]$ModelName, [string]$BotBase)

    Write-Host ""
    Write-Host "==> Running LLM smoke test against $ApiBase/v1/chat/completions (model=$ModelName)..." -ForegroundColor Cyan
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $payload = @{
        model       = $ModelName
        temperature = 0.0
        max_tokens  = 40
        messages    = @(
            @{ role = "system"; content = "Antwoord kort in het Nederlands met maximaal 1 zin." }
            @{ role = "user"; content = "Zeg alleen: LLM werkt." }
        )
    } | ConvertTo-Json -Depth 5

    $llmResp = Invoke-RestMethod -Uri "$ApiBase/v1/chat/completions" -Method Post -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($payload)) -TimeoutSec 60
    $sw.Stop()
    $reply = $llmResp.choices[0].message.content.Trim()
    Write-Host "    LLM OK ($($sw.ElapsedMilliseconds) ms): $reply" -ForegroundColor Green

    # If cmd/bot is running locally, also test end-to-end RAG + LLM!
    try {
        $health = Invoke-RestMethod -Uri "$BotBase/api/chat/health" -Method Get -TimeoutSec 2
        if ($health.status -eq "ok") {
            Write-Host "==> Testing end-to-end cmd/bot at $BotBase/api/chat ..." -ForegroundColor Cyan
            $sw2 = [System.Diagnostics.Stopwatch]::StartNew()
            $botPayload = @{ question = "Wat zijn de bezoekuren?" } | ConvertTo-Json
            $botResp = Invoke-RestMethod -Uri "$BotBase/api/chat" -Method Post -ContentType "application/json; charset=utf-8" -Body ([System.Text.Encoding]::UTF8.GetBytes($botPayload)) -TimeoutSec 60
            $sw2.Stop()
            Write-Host "    Bot OK ($($sw2.ElapsedMilliseconds) ms, mode=$($botResp.mode)):" -ForegroundColor Green
            Write-Host "    Answer : $($botResp.answer)" -ForegroundColor White
            if ($botResp.sources) {
                $urls = ($botResp.sources | ForEach-Object { $_.url }) -join ", "
                Write-Host "    Sources: $urls" -ForegroundColor DarkGray
            }
        }
    } catch {
        Write-Host "    (cmd/bot not running on $BotBase - start it via VS Code 'Debug Chat Bot' or 'go run ./cmd/bot' to test end-to-end)" -ForegroundColor DarkGray
    }
}

if ($Stop) {
    Write-Host "==> Stopping local LLM (Engine=$Engine)..." -ForegroundColor Yellow
    switch ($Engine) {
        "podman" {
            if (Test-CommandExists "podman") {
                & podman stop $ContainerName 2>$null | Out-Null
                Write-Host "Stopped Podman container '$ContainerName'." -ForegroundColor Green
            }
        }
        "llamacpp" {
            if (Test-Path $PidFile) {
                $procId = Get-Content $PidFile -ErrorAction SilentlyContinue
                if ($procId) { Stop-Process -Id ([int]$procId) -Force -ErrorAction SilentlyContinue }
                Remove-Item $PidFile -Force -ErrorAction SilentlyContinue
            }
            Get-Process -Name "llama-server" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
            Write-Host "Stopped llama-server." -ForegroundColor Green
        }
        "ollama" {
            Get-Process -Name "ollama" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
            Write-Host "Stopped ollama." -ForegroundColor Green
        }
    }
    exit 0
}

Write-Host "==> Starting local dev LLM (Engine=$Engine, Model=$Model, Port=$Port)" -ForegroundColor Cyan

$effectiveModel = $Model

switch ($Engine) {
    "ollama" {
        if (-not (Test-CommandExists "ollama")) {
            Write-Host "Ollama not found. Installing via winget..." -ForegroundColor Yellow
            if (-not (Test-CommandExists "winget")) {
                throw "winget is not available. Download Ollama manually from https://ollama.com/download/windows"
            }
            winget install --id Ollama.Ollama --exact --accept-package-agreements --accept-source-agreements
            $ollamaBin = Join-Path $env:LOCALAPPDATA "Programs\Ollama"
            if (Test-Path $ollamaBin) {
                $env:Path = "$ollamaBin;$env:Path"
            }
        }

        $env:OLLAMA_HOST = "127.0.0.1:$Port"
        $env:OLLAMA_NUM_PARALLEL = "1"
        $env:OLLAMA_MAX_LOADED_MODELS = "1"
        $env:OLLAMA_MAX_QUEUE = "4"
        $env:OLLAMA_KEEP_ALIVE = "10m"

        if (-not (Wait-HttpReady -Url "$BaseUrl/api/tags" -TimeoutSeconds 2)) {
            Write-Host "Starting ollama serve on $BaseUrl ..." -ForegroundColor Green
            Start-Process -FilePath "ollama" -ArgumentList "serve" -WindowStyle Hidden
            if (-not (Wait-HttpReady -Url "$BaseUrl/api/tags" -TimeoutSeconds 25)) {
                throw "Ollama server did not become ready on $BaseUrl"
            }
        } else {
            Write-Host "Ollama server already running on $BaseUrl" -ForegroundColor Green
        }

        if (Test-OllamaModelInstalled -ApiBase $BaseUrl -ModelName $Model) {
            Write-Host "Model '$Model' is already downloaded. Skipping pull." -ForegroundColor Green
        } else {
            Write-Host "Pulling model '$Model'..." -ForegroundColor Cyan
            & ollama pull $Model
            if ($LASTEXITCODE -ne 0) { throw "ollama pull $Model failed" }
        }
    }

    "podman" {
        if (-not (Test-CommandExists "podman")) {
            throw "podman not found in PATH. Install Podman Desktop / Podman CLI first."
        }

        & podman volume exists $VolumeName 2>$null
        if ($LASTEXITCODE -ne 0) {
            & podman volume create $VolumeName | Out-Null
        }

        $running = & podman ps --filter "name=^${ContainerName}$" --format "{{.Names}}"
        if (-not $running) {
            $exists = & podman ps -a --filter "name=^${ContainerName}$" --format "{{.Names}}"
            if ($exists) {
                Write-Host "Starting existing Podman container '$ContainerName'..." -ForegroundColor Green
                & podman start $ContainerName | Out-Null
            } else {
                Write-Host "Creating resource-capped Podman container '$ContainerName' (RAM=$MemoryLimit, CPUs=$CpuLimit)..." -ForegroundColor Green
                & podman run -d `
                    --name $ContainerName `
                    -p "127.0.0.1:${Port}:11434" `
                    --memory=$MemoryLimit `
                    --cpus=$CpuLimit `
                    --security-opt=no-new-privileges:true `
                    -e OLLAMA_NUM_PARALLEL=1 `
                    -e OLLAMA_MAX_LOADED_MODELS=1 `
                    -e OLLAMA_MAX_QUEUE=4 `
                    -e OLLAMA_KEEP_ALIVE=10m `
                    -v "${VolumeName}:/root/.ollama" `
                    docker.io/ollama/ollama:latest | Out-Null
            }
        }

        if (-not (Wait-HttpReady -Url "$BaseUrl/api/tags" -TimeoutSeconds 30)) {
            throw "Podman Ollama container did not become ready on $BaseUrl"
        }

        if (Test-OllamaModelInstalled -ApiBase $BaseUrl -ModelName $Model) {
            Write-Host "Model '$Model' is already downloaded in '$ContainerName'. Skipping pull." -ForegroundColor Green
        } else {
            Write-Host "Pulling model '$Model' inside container '$ContainerName'..." -ForegroundColor Cyan
            & podman exec $ContainerName ollama pull $Model
            if ($LASTEXITCODE -ne 0) { throw "podman exec ollama pull $Model failed" }
        }
    }

    "llamacpp" {
        if (-not (Test-CommandExists "llama-server")) {
            Write-Host "llama-server not found. Installing llama.cpp via winget..." -ForegroundColor Yellow
            if (-not (Test-CommandExists "winget")) {
                throw "winget is not available. Download llama.cpp manually from https://github.com/ggml-org/llama.cpp/releases"
            }
            winget install --id ggml.llamacpp --exact --accept-package-agreements --accept-source-agreements
            if (-not (Test-CommandExists "llama-server")) {
                throw "llama-server installed. Open a new terminal so PATH refreshes, then re-run this script."
            }
        }

        New-Item -ItemType Directory -Force -Path $ModelsDir | Out-Null
        $ggufFile = Join-Path $ModelsDir "Qwen2.5-3B-Instruct-Q4_K_M.gguf"
        $ggufUrl = "https://huggingface.co/Qwen/Qwen2.5-3B-Instruct-GGUF/resolve/main/qwen2.5-3b-instruct-q4_k_m.gguf"
        $effectiveModel = "qwen2.5-3b"

        if ((Test-Path $ggufFile) -and ((Get-Item $ggufFile).Length -gt 1MB)) {
            Write-Host "Model already downloaded: $ggufFile (skipping download)" -ForegroundColor Green
        } else {
            Write-Host "Downloading Qwen2.5-3B-Instruct Q4_K_M (~2.0 GB) to $ggufFile ..." -ForegroundColor Cyan
            Invoke-WebRequest -Uri $ggufUrl -OutFile $ggufFile
        }

        if (-not (Wait-HttpReady -Url "$BaseUrl/health" -TimeoutSeconds 2)) {
            Write-Host "Starting llama-server in background on $BaseUrl ..." -ForegroundColor Green
            $proc = Start-Process -FilePath "llama-server" -ArgumentList @(
                "--model", $ggufFile,
                "--alias", $effectiveModel,
                "--host", "127.0.0.1",
                "--port", "$Port",
                "--ctx-size", "4096",
                "--parallel", "1",
                "--threads", "4"
            ) -WindowStyle Hidden -PassThru
            $proc.Id | Out-File -FilePath $PidFile -Encoding ascii
            if (-not (Wait-HttpReady -Url "$BaseUrl/health" -TimeoutSeconds 30)) {
                throw "llama-server did not become ready on $BaseUrl"
            }
        } else {
            Write-Host "llama-server already running on $BaseUrl" -ForegroundColor Green
        }
    }
}

Write-Host ""
Write-Host "Ready! OpenAI-compatible endpoint: $BaseUrl/v1/chat/completions" -ForegroundColor Green
Write-Host "cmd/bot env: LLM_API_URL=$BaseUrl/v1/chat/completions  LLM_MODEL=$effectiveModel" -ForegroundColor DarkGray
Write-Host "Stop with  : .\scripts\run-llm.ps1 -Engine $Engine -Stop" -ForegroundColor DarkGray

if ($Test) {
    Invoke-SmokeTest -ApiBase $BaseUrl -ModelName $effectiveModel -BotBase $BotUrl
}

