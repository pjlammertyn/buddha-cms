#!/usr/bin/env bash
# Downloads, starts, tests, and stops a low-RAM local LLM server (Ollama, Podman+Ollama, or llama.cpp)
# for local dev testing with cmd/bot (http://127.0.0.1:11434/v1/chat/completions).
#
# Examples:
#   ./scripts/run-llm.sh --test
#   ./scripts/run-llm.sh --engine podman --model qwen2.5:3b --test
#   ./scripts/run-llm.sh --engine llamacpp --test
#   ./scripts/run-llm.sh --engine podman --stop

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENGINE="ollama"
MODEL="qwen2.5:7b"
PORT="11434"
BOT_URL="http://127.0.0.1:8083"
MEMORY_LIMIT="7g"
CPU_LIMIT="2"
MODELS_DIR="${SCRIPT_DIR}/../.llm-models"
RUN_TEST=false
DO_STOP=false

CONTAINER_NAME="cms-llm-dev"
VOLUME_NAME="cms-ollama-models"

usage() {
  cat <<EOF
Usage: $(basename "$0") [OPTIONS]

Options:
  --engine <ollama|podman|llamacpp>   LLM runtime (default: ollama)
  --model <name>                      Ollama model tag (default: gemma3:4b; e.g. qwen2.5:3b)
  --port <port>                       Local listen port (default: 11434)
  --bot-url <url>                     Local cmd/bot URL for end-to-end test (default: http://127.0.0.1:8083)
  --memory <limit>                    Podman RAM limit (default: 4g)
  --cpus <limit>                      Podman CPU limit (default: 2)
  --models-dir <dir>                  Directory for downloaded GGUF models (default: ./.llm-models)
  --test                              Run a live smoke test against the LLM (and cmd/bot if running)
  --stop                              Stop the local dev LLM container/process
  -h, --help                          Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --engine)     ENGINE="$2"; shift 2 ;;
    --model)      MODEL="$2"; shift 2 ;;
    --port)       PORT="$2"; shift 2 ;;
    --bot-url)    BOT_URL="$2"; shift 2 ;;
    --memory)     MEMORY_LIMIT="$2"; shift 2 ;;
    --cpus)       CPU_LIMIT="$2"; shift 2 ;;
    --models-dir) MODELS_DIR="$2"; shift 2 ;;
    --test)       RUN_TEST=true; shift ;;
    --stop)       DO_STOP=true; shift ;;
    -h|--help)    usage; exit 0 ;;
    *)            echo "Unknown option: $1" >&2; usage; exit 1 ;;
  esac
done

BASE_URL="http://127.0.0.1:${PORT}"
PID_FILE="${MODELS_DIR}/llama-server.pid"
OLLAMA_PID_FILE="${MODELS_DIR}/ollama.pid"

wait_http_ready() {
  local url="$1"
  local timeout="${2:-30}"
  local elapsed=0
  while (( elapsed < timeout * 2 )); do
    if curl -fsS --max-time 2 "$url" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
    elapsed=$((elapsed + 1))
  done
  return 1
}

ollama_model_installed() {
  local api_base="$1"
  local model_name="$2"
  local want="$model_name"
  if [[ "$want" != *:* ]]; then
    want="${want}:latest"
  fi
  local tags
  tags=$(curl -fsS --max-time 5 "${api_base}/api/tags" 2>/dev/null || true)
  [[ "$tags" == *"\"name\":\"${model_name}\""* || "$tags" == *"\"name\":\"${want}\""* ]]
}

run_smoke_test() {
  local api_base="$1"
  local model_name="$2"
  local bot_base="$3"

  echo ""
  echo "==> Running LLM smoke test against ${api_base}/v1/chat/completions (model=${model_name})..."
  local resp
  resp=$(curl -fsS --max-time 60 "${api_base}/v1/chat/completions" \
    -H "Content-Type: application/json" \
    -d "{\"model\":\"${model_name}\",\"temperature\":0.0,\"max_tokens\":40,\"messages\":[{\"role\":\"system\",\"content\":\"Antwoord kort in het Nederlands met maximaal 1 zin.\"},{\"role\":\"user\",\"content\":\"Zeg alleen: LLM werkt.\"}]}")
  echo "    LLM OK: ${resp}"

  if curl -fsS --max-time 2 "${bot_base}/api/chat/health" >/dev/null 2>&1; then
    echo "==> Testing end-to-end cmd/bot at ${bot_base}/api/chat ..."
    local bot_resp
    bot_resp=$(curl -fsS --max-time 60 "${bot_base}/api/chat" \
      -H "Content-Type: application/json" \
      -d '{"question":"Wat zijn de bezoekuren?"}')
    echo "    Bot OK: ${bot_resp}"
  else
    echo "    (cmd/bot not running on ${bot_base} - start it with 'go run ./cmd/bot' to test end-to-end)"
  fi
}

if [[ "$DO_STOP" == "true" ]]; then
  echo "==> Stopping local LLM (engine=${ENGINE})..."
  case "$ENGINE" in
    podman)
      podman stop "$CONTAINER_NAME" >/dev/null 2>&1 || true
      echo "Stopped Podman container '${CONTAINER_NAME}'."
      ;;
    llamacpp)
      if [[ -f "$PID_FILE" ]]; then
        kill "$(cat "$PID_FILE")" >/dev/null 2>&1 || true
        rm -f "$PID_FILE"
      fi
      pkill -f "llama-server.*--port ${PORT}" >/dev/null 2>&1 || true
      echo "Stopped llama-server."
      ;;
    ollama)
      if [[ -f "$OLLAMA_PID_FILE" ]]; then
        kill "$(cat "$OLLAMA_PID_FILE")" >/dev/null 2>&1 || true
        rm -f "$OLLAMA_PID_FILE"
      fi
      echo "Stopped local ollama process (if started by this script)."
      ;;
    *)
      echo "Unsupported engine: ${ENGINE}" >&2; exit 1 ;;
  esac
  exit 0
fi

echo "==> Starting local dev LLM (engine=${ENGINE}, model=${MODEL}, port=${PORT})"
EFFECTIVE_MODEL="$MODEL"

case "$ENGINE" in
  ollama)
    if ! command -v ollama >/dev/null 2>&1; then
      echo "Ollama not found. Installing via official install script..."
      curl -fsSL https://ollama.com/install.sh | sh
    fi

    export OLLAMA_HOST="127.0.0.1:${PORT}"
    export OLLAMA_NUM_PARALLEL=1
    export OLLAMA_MAX_LOADED_MODELS=1
    export OLLAMA_MAX_QUEUE=4
    export OLLAMA_KEEP_ALIVE=10m

    if ! wait_http_ready "${BASE_URL}/api/tags" 2; then
      mkdir -p "$MODELS_DIR"
      echo "Starting ollama serve on ${BASE_URL} ..."
      nohup ollama serve >"${MODELS_DIR}/ollama.log" 2>&1 &
      echo $! >"$OLLAMA_PID_FILE"
      if ! wait_http_ready "${BASE_URL}/api/tags" 25; then
        echo "Ollama server did not become ready on ${BASE_URL}" >&2
        exit 1
      fi
    else
      echo "Ollama server already running on ${BASE_URL}"
    fi

    if ollama_model_installed "$BASE_URL" "$MODEL"; then
      echo "Model '${MODEL}' is already downloaded. Skipping pull."
    else
      echo "Pulling model '${MODEL}'..."
      ollama pull "$MODEL"
    fi
    ;;

  podman)
    if ! command -v podman >/dev/null 2>&1; then
      echo "podman not found in PATH." >&2
      exit 1
    fi

    if ! podman volume exists "$VOLUME_NAME" >/dev/null 2>&1; then
      podman volume create "$VOLUME_NAME" >/dev/null
    fi

    if [[ -z "$(podman ps --filter "name=^${CONTAINER_NAME}$" --format '{{.Names}}')" ]]; then
      if [[ -n "$(podman ps -a --filter "name=^${CONTAINER_NAME}$" --format '{{.Names}}')" ]]; then
        echo "Starting existing Podman container '${CONTAINER_NAME}'..."
        podman start "$CONTAINER_NAME" >/dev/null
      else
        echo "Creating resource-capped Podman container '${CONTAINER_NAME}' (RAM=${MEMORY_LIMIT}, CPUs=${CPU_LIMIT})..."
        podman run -d \
          --name "$CONTAINER_NAME" \
          -p "127.0.0.1:${PORT}:11434" \
          --memory="$MEMORY_LIMIT" \
          --cpus="$CPU_LIMIT" \
          --security-opt=no-new-privileges:true \
          -e OLLAMA_NUM_PARALLEL=1 \
          -e OLLAMA_MAX_LOADED_MODELS=1 \
          -e OLLAMA_MAX_QUEUE=4 \
          -e OLLAMA_KEEP_ALIVE=10m \
          -v "${VOLUME_NAME}:/root/.ollama:Z" \
          docker.io/ollama/ollama:latest >/dev/null
      fi
    fi

    if ! wait_http_ready "${BASE_URL}/api/tags" 30; then
      echo "Podman Ollama container did not become ready on ${BASE_URL}" >&2
      exit 1
    fi

    if ollama_model_installed "$BASE_URL" "$MODEL"; then
      echo "Model '${MODEL}' is already downloaded in '${CONTAINER_NAME}'. Skipping pull."
    else
      echo "Pulling model '${MODEL}' inside container '${CONTAINER_NAME}'..."
      podman exec "$CONTAINER_NAME" ollama pull "$MODEL"
    fi
    ;;

  llamacpp)
    if ! command -v llama-server >/dev/null 2>&1; then
      echo "llama-server not found in PATH." >&2
      echo "Install llama.cpp first (e.g. 'brew install llama.cpp' on macOS, or download from https://github.com/ggml-org/llama.cpp/releases)." >&2
      exit 1
    fi

    mkdir -p "$MODELS_DIR"
    GGUF_FILE="${MODELS_DIR}/Qwen2.5-3B-Instruct-Q4_K_M.gguf"
    GGUF_URL="https://huggingface.co/Qwen/Qwen2.5-3B-Instruct-GGUF/resolve/main/qwen2.5-3b-instruct-q4_k_m.gguf"
    EFFECTIVE_MODEL="qwen2.5-3b"

    if [[ -s "$GGUF_FILE" ]]; then
      echo "Model already downloaded: ${GGUF_FILE} (skipping download)"
    else
      echo "Downloading Qwen2.5-3B-Instruct Q4_K_M (~2.0 GB) to ${GGUF_FILE} ..."
      curl -fL --progress-bar -o "$GGUF_FILE" "$GGUF_URL"
    fi

    if ! wait_http_ready "${BASE_URL}/health" 2; then
      echo "Starting llama-server in background on ${BASE_URL} ..."
      nohup llama-server \
        --model "$GGUF_FILE" \
        --alias "$EFFECTIVE_MODEL" \
        --host 127.0.0.1 \
        --port "$PORT" \
        --ctx-size 4096 \
        --parallel 1 \
        --threads 4 \
        >"${MODELS_DIR}/llama-server.log" 2>&1 &
      echo $! >"$PID_FILE"
      if ! wait_http_ready "${BASE_URL}/health" 30; then
        echo "llama-server did not become ready on ${BASE_URL}" >&2
        exit 1
      fi
    else
      echo "llama-server already running on ${BASE_URL}"
    fi
    ;;

  *)
    echo "Unsupported engine: ${ENGINE} (use ollama, podman, or llamacpp)" >&2
    exit 1
    ;;
esac

echo ""
echo "Ready! OpenAI-compatible endpoint: ${BASE_URL}/v1/chat/completions"
echo "cmd/bot env: LLM_API_URL=${BASE_URL}/v1/chat/completions  LLM_MODEL=${EFFECTIVE_MODEL}"
echo "Stop with  : ./scripts/run-llm.sh --engine ${ENGINE} --stop"

if [[ "$RUN_TEST" == "true" ]]; then
  run_smoke_test "$BASE_URL" "$EFFECTIVE_MODEL" "$BOT_URL"
fi
