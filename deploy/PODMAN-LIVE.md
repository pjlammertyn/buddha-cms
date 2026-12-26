# Podman Deployment Manual — Live Production (`wwwlive`, Separate VPS)

This guide runs the **Level 3 — Hardened Enterprise** **Live Production** stack on a **separate public Linux VPS** using **Rootless Podman + systemd Quadlets only** (**no Docker Compose**, **zero CMS Admin container deployed in production**). It is **completely separate** from your on-premise Draft server ([`deploy/PODMAN-DRAFT.md`](PODMAN-DRAFT.md)).

> **Prerequisites First:** Complete host OS setup on the Live VPS in [`deploy/PODMAN.md`](PODMAN.md) (`SERVICE_USER=wwwlive`, `loginctl enable-linger wwwlive`, cgroup v2 `Delegate=yes`, firewalld `443 -> 8443` open to HTTPS, and optional private registry auth).

### Architecture Inside `cms-live-pod` (`-p 8443:8443`)

On Live, **Nginx already serves the static site** — so it also handles **TLS/SSL offloading directly on `:8443`** and routes dynamic endpoints over loopback inside `cms-live-pod` (no extra HAProxy hop needed):
- **Nginx (`cms-proxy-live`, `deploy/nginx.live.conf` + `deploy/nginx-security-headers.conf`)** — terminates TLS on `:8443` (firewalld forwards `443 -> 8443`), serves pre-rendered static HTML (`~/www`), precompressed `.br`/`.gz`, and RFC 9842 `.dcz` delta assets, enforces security headers & per-IP rate limits, blocks `/rag/`, and routes:
  - `/api/chat*` -> `127.0.0.1:8082` (`cms-bot-live`)
  - `/api/*` -> `127.0.0.1:8081` (`cms-api-live`)
- **Stateless Site API (`cms-api-live`)** — distroless Go container (`127.0.0.1:8081`, `64 MB` RAM cap, read-only rootfs), pulled from `ghcr.io/pjlammertyn/buddha-cms/api@sha256:<digest>` (zero CMS code).
- **Isolated RAG Chat Bot (`cms-bot-live`, *optional*)** — distroless Go container (`127.0.0.1:8082`, `128 MB` RAM cap) with pure-Go BM25 + optional hybrid retrieval (`int8` quantized embeddings + RRF, automatic BM25 fallback), strict grounding, anti-hallucination phone/price verification, 30-minute response cache, and concurrency semaphore.
- **Local Low-RAM LLM (`cms-llm-live`, *optional*)** — runs **outside the pod** strictly on the `--internal` `cms-live-ai-internal` network (`5632m` RAM cap for `gemma3:4b` + `bge-m3` on an 8 GB host, or `4 GB` for BM25-only; `2 CPU` cap, zero host ports, zero internet egress).
- **CrowdSec (`cms-crowdsec-live`, *optional*)** — behavioral intrusion prevention reading Nginx access logs and banning abusive IPs / scrapers / 429 flooders.

---

## 1. Switch to `wwwlive`, Pull Images & Set Up CI/CD SFTP Deploy Key

Switch into a full systemd login shell for `wwwlive`:

```bash
sudo machinectl shell wwwlive@

export REGISTRY="ghcr.io/pjlammertyn/buddha-cms"

# Level 3 requires pinning every image to an immutable @sha256:<digest> (never :latest).
# Resolve current digests first, e.g.:
#   podman inspect --format '{{.RepoDigests}}' "${REGISTRY}/api:latest"
podman pull "${REGISTRY}/api@sha256:<digest>"
podman pull "${REGISTRY}/bot@sha256:<digest>"
podman pull "${REGISTRY}/prerender@sha256:<digest>"
```

Create persistent directories (`~/www` holds CI-deployed static HTML/assets/pagefind/rag, `~/forms` holds deployed `forms/*.yaml`, `~/api_db` holds SQLite form submissions):

```bash
mkdir -p ~/www ~/forms ~/api_db ~/.config/containers/systemd
```

### Generate the CI/CD SFTP Deploy SSH Key (`SFTP_SSH_KEY`)

Generate a dedicated passwordless Ed25519 key pair so your site repo's CI pipeline (`live` branch) can push static files and `forms/*.yaml` over SSH/SFTP without a password:

```bash
ssh-keygen -t ed25519 -a 100 -N "" -C "ci-deploy@buddha-cms-live" -f ~/.ssh/id_ci_deploy_ed25519
cat ~/.ssh/id_ci_deploy_ed25519.pub >> ~/.ssh/authorized_keys

chmod 700 ~/.ssh
chmod 600 ~/.ssh/*
# On SELinux hosts (RHEL / Rocky Linux / AlmaLinux):
restorecon -Rv ~/.ssh

# Copy the base64 private key into your CI secret SFTP_SSH_KEY:
base64 -w 0 ~/.ssh/id_ci_deploy_ed25519; echo

# Pin the server host key into your CI variable/secret SFTP_KNOWN_HOSTS:
ssh-keyscan -p 22 "$(hostname -f)"
```

*Or build static output and Live containers locally:*

```bash
# 1. Build Lit frontend bundle
cd frontend && npm ci && npm run build && cd ..

# 2. Split prerender tasks (HTML -> Pagefind -> RAG)
#    (Optional: set RAG_EMBED_API_URL=http://127.0.0.1:11434/api/embed RAG_EMBED_MODEL=bge-m3
#     before -task=rag for hybrid retrieval; keep dist/rag/embed-cache.json cached in CI)
go run ./cmd/prerender -task=html -site ./site -out ./dist
go run ./cmd/prerender -task=pagefind -site ./site -out ./dist
go run ./cmd/prerender -task=rag -site ./site -out ./dist

# 3. Build distroless Live Go containers with Podman
podman build -f cmd/api/Dockerfile -t localhost/cms-api-live:latest .
podman build -f cmd/bot/Dockerfile -t localhost/cms-bot-live:latest .
```

---

## 2. Create Environment Files (`0600`) & Static Nginx Config

Generate strong unique secrets (`FORM_RESULTS_SECRET_LIVE` must match `LIVE_API_SECRET` in `wwwdraft`'s `~/cms.env`):

```bash
FORM_RESULTS_SECRET_LIVE=$(openssl rand -hex 32)
ALTCHA_HMAC_SECRET_LIVE=$(openssl rand -hex 32)

cat <<'EOF' > ~/llm.env
OLLAMA_NUM_PARALLEL=1
OLLAMA_MAX_LOADED_MODELS=2
OLLAMA_MAX_QUEUE=4
OLLAMA_KEEP_ALIVE=-1
EOF

cat <<'EOF' > ~/bot.env
HOST=0.0.0.0
PORT=8082
RAG_INDEX_PATH=/data/rag/index.json
# Omit RAG_EMBED_API_URL to run BM25-only without query embeddings
RAG_EMBED_API_URL=http://cms-llm-live:11434/api/embed
RAG_EMBED_MODEL=bge-m3
RAG_EMBED_TIMEOUT_SEC=5

LLM_API_URL=http://cms-llm-live:11434/v1/chat/completions
LLM_MODEL=gemma3:4b
LLM_TIMEOUT_SEC=120
LLM_KEEP_ALIVE=-1
LLM_THINK=false

BOT_MAX_CONCURRENT=2
BOT_RATE_LIMIT_PER_MIN=5
BOT_CACHE_TTL_MIN=30
TRUSTED_PROXIES=127.0.0.0/8,::1/128,10.89.0.0/16
EOF

cat <<EOF > ~/api.env
HOST=0.0.0.0
PORT=8081
ALTCHA_HMAC_SECRET=${ALTCHA_HMAC_SECRET_LIVE}
CORS_ALLOWED_ORIGIN=https://www.example.com
TRUSTED_PROXIES=127.0.0.0/8,::1/128,10.89.0.0/16

# --- SQLite Submissions & Read-Only Deployed Forms ---
FORMS_STORAGE=local
FORMS_DIR=/site/forms
FORMS_SYNC_INTERVAL_SEC=30
FORM_DB_PATH=/data/db/forms.db

# --- On-Premise Draft Admin Results Bridge (fail-closed when either is empty) ---
FORM_RESULTS_ALLOWED_IPS=<ON-PREM-DRAFT-EGRESS-IP>/32
FORM_RESULTS_SECRET=${FORM_RESULTS_SECRET_LIVE}
EOF

chmod 600 ~/llm.env ~/bot.env ~/api.env
```

### Install TLS Certificates & `deploy/nginx.live.conf`

Nginx handles static delivery, RFC 9842 `.dcz` negotiation, **TLS offloading on `:8443`**, rate limiting, and routing to `127.0.0.1:8081` (`cmd/api`) and `127.0.0.1:8082` (`cmd/bot`) inside `cms-live-pod`:

```bash
mkdir -p ~/certs

# Copy the repository's Live Nginx config & security headers snippet into ~/
# (Update server_name in ~/nginx.live.conf to match your public domain, e.g. www.example.com)
cp /path/to/buddha-cms/deploy/nginx.live.conf ~/nginx.live.conf
cp /path/to/buddha-cms/deploy/nginx-security-headers.conf ~/nginx-security-headers.conf

# Install your TLS certificate chain and private key (e.g. from Let's Encrypt / Certbot or corporate CA)
install -m 644 /path/to/fullchain.pem ~/certs/server.crt
install -m 600 /path/to/privkey.pem   ~/certs/server.key
chmod 600 ~/certs/server.key
```

---

## 3. Create Isolated Live Networks & Volumes

Put `cms-llm-live` on an `--internal` network so it has **no internet egress** and can only be reached by `cms-bot-live`:

```bash
podman network create cms-live-edge
podman network create --internal cms-live-ai-internal

podman volume create cms-live-nginx-logs
podman volume create cms-live-ollama-models
podman volume create cms-live-crowdsec-db
podman volume create cms-live-crowdsec-config
```

---

## 4. Start the Resource-Capped LLM (`cms-llm-live`) and Pull Chat + Embedding Models

Recommended low-RAM **chat** models for Dutch + strict instruction following:
- **`gemma3:4b`** (~3.3 GB runtime RAM, best Dutch quality and comfortable on an 8 GB CPU host; preferred over `gemma4:e4b`, which requires ~5.5–6+ GB RAM alone and enables thinking mode by default)
- **`qwen2.5:3b`** (~2.2 GB runtime RAM, very fast on CPU, lowest RAM)

Recommended multilingual **embedding** models (optional — omit `RAG_EMBED_API_URL` for BM25-only):
- **`bge-m3`** *(default — ~1.5–1.8 GB runtime RAM, 8,192-token context, best Dutch/medical retrieval on 8 GB hosts)*
- **`paraphrase-multilingual`** *(~1 GB runtime RAM, 512-token context, lower-RAM fallback)*

```bash
# 5632m (~5.5 GiB) RAM / 6144m swap holds both gemma3:4b + bge-m3 warm on an 8 GB host
# while leaving ~2–2.5 GB for Linux + Nginx + API + Bot + CrowdSec.
# OLLAMA_MAX_LOADED_MODELS=2 is required so Ollama keeps both models resident instead of
# evicting/reloading on every chat request (use --memory=4g and MAX_LOADED_MODELS=1 for BM25-only).
podman run -d \
  --name cms-llm-live \
  --network cms-live-ai-internal \
  --memory=5632m --memory-swap=6144m --cpus=2.0 \
  --security-opt=no-new-privileges:true \
  -e OLLAMA_NUM_PARALLEL=1 \
  -e OLLAMA_MAX_LOADED_MODELS=2 \
  -e OLLAMA_MAX_QUEUE=4 \
  -e OLLAMA_KEEP_ALIVE=-1 \
  -v cms-live-ollama-models:/root/.ollama:Z \
  docker.io/ollama/ollama@sha256:<digest>

# Temporarily pull the models once (needs internet during pull, or copy from host):
podman network connect cms-live-edge cms-llm-live
podman exec -it cms-llm-live ollama pull gemma3:4b
podman exec -it cms-llm-live ollama pull bge-m3
podman network disconnect cms-live-edge cms-llm-live
```

> **Tip:** Disconnecting `cms-live-edge` after `ollama pull` leaves `cms-llm-live` 100% air-gapped on `cms-live-ai-internal`.

> **Note — CI/CD Runner Connectivity for Hybrid Retrieval:** Because `cms-llm-live` stays air-gapped on `cms-live-ai-internal`, CI/CD runners cannot call it directly during Step 5 (`build_rag_index`). To generate quantized `int8` embeddings in CI/CD, your **CI/CD runner must be able to connect to an Ollama (`/api/embed`) or `/v1/embeddings` endpoint** (such as an internal Ollama instance on the runner network) running the exact same `RAG_EMBED_MODEL` (`bge-m3`) used by `cms-bot-live` — otherwise leave `RAG_EMBED_API_URL` empty in CI for BM25-only indexing.

### Model Sizing & Hardware Comparison (3 Server Tiers)

Pick the tier that matches your server hardware. On a **CPU-only** host, token generation is memory-bandwidth-bound, so doubling model weights roughly doubles reply latency; adding a **GPU with enough VRAM** keeps the full model in VRAM and drops reply times to a few seconds.

#### Tier 1 — Small CPU-Only Server (`8–9 GB RAM`, `2–4 vCPU`, No GPU) *(Current Low-Traffic Live)*
Linux + Podman + Nginx + `cms-api-live` + `cms-bot-live` + CrowdSec use **~1.5 GB RAM**, leaving **~6.5–7.5 GB** for `cms-llm-live`:

| Chat + Embedding Stack | Ollama RAM *(Total Host)* | CPU / GPU Load | Expected Reply Time | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `llama3.2:3b` + `paraphrase-multilingual` | ~3.0 GB *(~4.5 GB)* | 100% of 2 vCPU / 0% GPU | **~6–12 s** | Very fast and light, weaker Dutch grammar than `gemma3:4b` or `qwen3.5:4b`. |
| `qwen2.5:3b` + `paraphrase-multilingual` | ~3.2 GB *(~4.7 GB)* | 100% of 2 vCPU / 0% GPU | **~6–12 s** | Lowest RAM & fastest CPU replies, slightly simpler Dutch phrasing. |
| `gemma3:4b` + `paraphrase-multilingual` | ~4.3 GB *(~5.8 GB)* | 100% of 2 vCPU / 0% GPU | **~10–18 s** | Safest extra RAM margin (`--memory=5g`, `MAX_LOADED_MODELS=2`). |
| **⭐ `gemma3:4b` + `bge-m3` (Sweet Spot)** | **~4.9–5.1 GB *(~6.4–6.6 GB)*** | **100% of 2 vCPU / 0% GPU** | **~10–20 s** | **Best quality-to-RAM balance on 8–9 GB:** 8,192-token Dutch/medical retrieval + crisp 4B generation (`--memory=5632m`, `MAX_LOADED_MODELS=2`). |
| `qwen3.5:4b` (`LLM_THINK=false`) + `bge-m3` | ~5.0–5.5 GB *(~6.5–7.0 GB)* | 100% of 2 vCPU / 0% GPU | **~12–22 s** | Strong Dutch runner-up sweet spot on 8–9 GB; requires `LLM_THINK=false` (default in `cmd/bot`). |
| `qwen2.5:7b` + BM25-only *(no embedder)* | ~5.0–5.5 GB *(~6.5–7.0 GB)* | 100% of 2 vCPU / 0% GPU | **~22–45 s** | Viable only without embeddings (`--memory=6g`, `MAX_LOADED_MODELS=1`); stronger prose, noticeably slower on CPU. |
| `deepseek-r1:8b` (`LLM_THINK=false`) + `bge-m3` | ~6.6–7.2 GB *(~8.1+ GB)* | 100% CPU + swap thrash | **~35–90+ s** | Too tight on 8–9 GB — move to Tier 2 (or run BM25-only with `--memory=6g`). |
| `qwen2.5:7b` + `bge-m3` | ~6.6–7.3 GB *(~8.1+ GB)* | 100% CPU + swap thrash | **~35–90+ s** | Not recommended on 8–9 GB — high OOM / swap risk under concurrent load. |
| `gemma4:e4b` + `bge-m3` | ~7.0–7.8 GB *(~8.5+ GB)* | 100% CPU + swap thrash | **~45–120+ s** | Not recommended on 8–9 GB — ~8B total params with per-layer embeddings + default thinking mode. |

#### Tier 2 — Medium Server (`16–32 GB RAM` + Entry/Mid GPU `12–16 GB VRAM`, e.g. RTX 4060 Ti 16GB / RTX 4070 / L4 / T4)
Suitable for **medium traffic** and instant interactive UX (`OLLAMA_NUM_PARALLEL=2`, `BOT_MAX_CONCURRENT=3`):

| Chat + Embedding Stack | VRAM *(Host RAM)* | CPU / GPU Load | Expected Reply Time | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `gemma3:4b` + `bge-m3` | ~4.9 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 40–70% GPU burst | **~1–2 s** | Ultra-fast responses with plenty of VRAM headroom for parallel requests. |
| `llama3.1:8b` + `bge-m3` | ~6.5 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 60–80% GPU burst | **~2–3 s** | Fast non-thinking baseline; slightly weaker Dutch nuance than Qwen / Gemma 3. |
| `deepseek-r1:8b` (`LLM_THINK=false`) + `bge-m3` | ~6.8 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 60–85% GPU burst | **~2–4 s** | Good distilled reasoning model (**~6–15 s** if `LLM_THINK=true`). |
| `qwen2.5:7b` + `bge-m3` | ~6.8 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 60–85% GPU burst | **~2–4 s** | Great on 12 GB VRAM when extra KV-cache concurrency headroom is needed. |
| **`qwen3.5:9b` (`LLM_THINK=false`) + `bge-m3` (12 GB GPU Sweet Spot)** | ~8.2–9.0 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 70–90% GPU burst | **~2–4 s** | **Sweet spot on 12 GB VRAM:** modern multilingual Dutch grammar + fast streaming with `LLM_THINK=false`. |
| `gemma4:e4b` (`LLM_THINK=false`) + `bge-m3` | ~6.5–7.5 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 60–80% GPU burst | **~2–4 s** | Works well once `LLM_THINK=false` disables default reasoning tokens (`think: false` / `reasoning_effort: "none"`). |
| `phi4:14b` + `bge-m3` | ~11.0–12.0 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 80–95% GPU burst | **~3–5 s** | Strong logic & precision; slightly less natural Dutch than `gemma3:12b` or `qwen3.5`. |
| **⭐ `gemma3:12b` + `bge-m3` (16 GB GPU Sweet Spot)** | **~10.5–11.5 GB VRAM *(~2.0 GB)*** | **~5–15% CPU / 80–95% GPU burst** | **~3–5 s** | **Best overall balance on 16 GB VRAM:** noticeably stronger multi-chunk Dutch synthesis under 5 s. |
| `qwen2.5:14b` + `bge-m3` | ~12.0–13.5 GB VRAM *(~2.0 GB)* | ~5–15% CPU / 85–95% GPU burst | **~3–6 s** | Top Dutch reasoning on 16 GB VRAM, tight KV-cache headroom if `OLLAMA_NUM_PARALLEL > 1`. |

> **16–32 GB CPU-only server (no GPU):** `qwen2.5:7b` + `bge-m3` or `qwen3.5:9b` (`LLM_THINK=false`) + `bge-m3` fits comfortably in RAM (~6.8–9 GB, **~15–35 s** on 4–8 fast cores), whereas 12B–14B models on CPU-only drop to ~2–5 tok/s (**~35–90 s/reply**).

#### Tier 3 — Large GPU Server (`32–64 GB RAM` + High-VRAM GPU `24–48 GB VRAM`, e.g. RTX 3090 / 4090 24GB, L40S, A100)
Suitable for **higher traffic**, complex multi-brochure synthesis, and fast build-time contextual summaries:

| Chat + Embedding Stack | VRAM *(Host RAM)* | CPU / GPU Load | Expected Reply Time | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `qwen2.5:14b` + `bge-m3` | ~12.5–13.5 GB VRAM *(~2.5 GB)* | ~5–10% CPU / 60–80% GPU burst | **~2–4 s** | Best high-concurrency dense choice on 24 GB VRAM (`OLLAMA_NUM_PARALLEL=3–4`). |
| `gpt-oss:20b` (`LLM_THINK=false`) + `bge-m3` | ~15.5–17.0 GB VRAM *(~2.5 GB)* | ~5–10% CPU / 65–85% GPU burst | **~2–4 s** | Fast MXFP4 Mixture-of-Experts on 24 GB VRAM; disable thinking via `LLM_THINK=false` for concise RAG. |
| `mistral-small3.2:24b` + `bge-m3` | ~16.5–18.0 GB VRAM *(~2.5 GB)* | ~5–10% CPU / 75–90% GPU burst | **~3–5 s** | Strong European/Dutch fluency and instruction following, comfortable inside 24 GB VRAM. |
| **⭐ `gemma3:27b` + `bge-m3` (24 GB VRAM Sweet Spot)** | **~19.5–21.5 GB VRAM *(~2.5 GB)*** | **~5–10% CPU / 85–95% GPU burst** | **~4–7 s** | **Best dense Tier 3 quality on 24 GB VRAM:** near-frontier Dutch clarity & strict grounding alongside `bge-m3`. |
| **⭐ `qwen4:35b-a3b` (`LLM_THINK=false`) + `bge-m3` (32–48 GB VRAM Speed + Quality Sweet Spot)** | **~22.0–24.5 GB VRAM *(~2.5 GB)*** | **~5–10% CPU / 70–90% GPU burst** | **~2–4 s** | **MoE sweet spot (35B total / ~3B active params/token):** near-35B reasoning at 4B streaming speed; fits 24 GB VRAM if `bge-m3` runs on CPU. |
| `deepseek-r1:32b` (`LLM_THINK=false`) + `bge-m3` | ~22.5–25.0 GB VRAM *(~2.5 GB)* | ~5–10% CPU / 90–100% GPU burst | **~5–9 s** | Strong reasoning (**~15–30 s** with `LLM_THINK=true`); 32–48 GB VRAM recommended with `bge-m3` in VRAM. |
| `qwen2.5:32b` + `bge-m3` | ~22.5–25.0 GB VRAM *(~2.5 GB)* | ~5–10% CPU / 90–100% GPU burst | **~5–9 s** | Strongest dense open-weight Dutch reasoning; best on **32–48 GB VRAM** (or keep `bge-m3` on CPU on a 24 GB card). |

#### Ultra-Large Open-Weight MoE Models (Multi-GPU / `64–512 GB` RAM or External API)

> **Important MoE Sizing Rule:** Even when a Mixture-of-Experts model activates only a small slice of parameters per token (e.g. `23B` active), **100% of total weights must still reside in VRAM/RAM** (~0.5–0.6 GB per 1B total parameters at 4-bit Q4). Models in this class require multi-GPU nodes, high-memory workstations, or an external OpenAI-compatible API (`LLM_API_URL` + `LLM_API_KEY`):
> - **`llama3.3:70b`** (~43 GB Q4 -> `48+ GB` VRAM or `64+ GB` unified RAM; ~4–8 s on 48 GB+ GPU, 1–2 tok/s on CPU).
> - **`gpt-oss:120b`** (~65 GB MXFP4 -> `80 GB` enterprise GPU such as A100/H100 80 GB).
> - **MiniMax-M3** (~428B total / ~23B active -> `~245 GB` Q4 -> multi-GPU server cluster or `256–512 GB` unified RAM).
> - **Full DeepSeek-V3 / DeepSeek-R1** (671B MoE -> `~380+ GB` Q4 -> enterprise multi-GPU cluster; use `deepseek-r1:8b` or `deepseek-r1:32b` distills for single-GPU hosts).

#### Multilingual Embedding Models Quick Reference

| Embedding Model | Download / Runtime Memory | Context Window | Retrieval Quality | Best Server Tier |
| :--- | :--- | :--- | :--- | :--- |
| **`bge-m3`** *(default)* | ~1.2 GB / **~1.5–1.8 GB** | 8,192 tokens | Highest Dutch & long-PDF accuracy | **All tiers (Tier 1+)** |
| `snowflake-arctic-embed2` | ~1.2 GB / **~1.5–2.0 GB** | 8,192 tokens | Frontier multilingual, similar footprint to `bge-m3` | Tier 2 / Tier 3 |
| `paraphrase-multilingual` | ~563 MB / **~0.9–1.2 GB** | 512 tokens | Solid Dutch coverage with extra RAM margin | Tight Tier 1 CPU hosts |
| `multilingual-e5-small` | ~250–350 MB / **~0.4–0.5 GB** | 512 tokens | Compact (no official Ollama tag; community GGUFs) | Ultra-low-RAM hosts |

#### Expected CI/CD Build Time Impact (`Step 5: build_rag_index`)

`PopulateEmbeddings` caches every chunk by `sha256(model + text)` in `.cache/rag/embed-cache.json` and embeds only cache misses in batches of `32`. Because Step 5 runs *after* HTML, `media_lib/`, and Pagefind are already live, it never delays publishing web pages.

For a typical ~1,500–2,500 chunk site (~63 batches cold vs. ~5–50 changed chunks on an incremental publish):

| Embedding Endpoint | 1st Cold Build *(empty cache / model change)* | Normal Incremental Publish *(1–10 edited pages / 1 PDF)* |
| :--- | :--- | :--- |
| **`bge-m3` on CPU (2–4 vCPU Ollama)** | **+2 to 6 min** *(~2–5 s per batch of 32)* | **+2 to 10 s** *(1–2 batches)* |
| **`paraphrase-multilingual` on CPU (2–4 vCPU Ollama)** | **+40 to 100 s** *(~0.6–1.5 s per batch)* | **+1 to 3 s** |
| **`bge-m3` on GPU (Tier 2 / Tier 3 Ollama)** | **+5 to 15 s** | **< 1 s** |
| **Hosted `/v1/embeddings` API** | **+20 to 50 s** *(network round-trips)* | **< 1–2 s** |

- **Related-entity edits:** Because chunk headers include `[SchemaLabel | Related: ...]`, renaming an entity linked to ~20 pages invalidates only those ~20–60 linked chunks (~5–15 s on CPU).
- **`int8` upload overhead:** Each 1,024-dim `bge-m3` vector compresses to ~1.4 KB base64 (~2.5–3 MB total for 2,000 chunks), adding <1 s to SFTP/S3 sync.
- **Graceful fallback:** Each batch uses `RAG_EMBED_TIMEOUT_SEC` (`120s` default in CI). On timeout or endpoint outage, `build_rag_index` logs a warning and still outputs and deploys a working BM25-only `dist/rag/index.json`.

> **GPU Passthrough with Podman (Tier 2 & Tier 3):** Install NVIDIA Container Toolkit CDI on the host (`nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml`), add `--device nvidia.com/gpu=all` to `podman run ... cms-llm-live`, raise `--memory` (e.g. `--memory=8g` for host KV/buffers) and `OLLAMA_NUM_PARALLEL=2` (`BOT_MAX_CONCURRENT=3` or `4`), and swap `LLM_MODEL` to your chosen tag.

---

## 5. Production Auto-Start with Rootless Podman Quadlets (`systemd`)

Place all Quadlet unit files in `~/.config/containers/systemd/` under `wwwlive` on the Live VPS (zero Docker Compose).

`cms-live-pod.pod` publishes only HTTPS `:8443` (firewalld forwards `443 -> 8443`). Inside the pod, `cms-proxy-live` (Nginx) serves static files, terminates TLS, and proxies `/api/*` -> `127.0.0.1:8081` (`cms-api-live`) and `/api/chat*` -> `127.0.0.1:8082` (`cms-bot-live`) directly. Meanwhile, `cms-llm-live` stays **outside the pod** strictly on `cms-live-ai-internal.network` (zero host ports, zero internet egress).

```bash
D=~/.config/containers/systemd
mkdir -p "$D"

cat <<'EOF' > "$D/cms-live-edge.network"
[Network]
NetworkName=cms-live-edge
EOF

cat <<'EOF' > "$D/cms-live-ai-internal.network"
[Network]
NetworkName=cms-live-ai-internal
Internal=true
EOF

cat <<'EOF' > "$D/cms-live-ollama-models.volume"
[Volume]
VolumeName=cms-live-ollama-models
EOF

cat <<'EOF' > "$D/cms-live-nginx-logs.volume"
[Volume]
VolumeName=cms-live-nginx-logs
EOF

cat <<'EOF' > "$D/cms-live-crowdsec-db.volume"
[Volume]
VolumeName=cms-live-crowdsec-db
EOF

cat <<'EOF' > "$D/cms-live-crowdsec-config.volume"
[Volume]
VolumeName=cms-live-crowdsec-config
EOF

cat <<'EOF' > "$D/cms-live-pod.pod"
[Unit]
Description=Buddha-CMS Live Production Pod (Nginx TLS/Static + API + optional Bot)

[Pod]
PodName=cms-live-pod
Network=cms-live-edge.network
Network=cms-live-ai-internal.network
# Only TLS :8443 is published (firewalld forwards public 443 -> 8443)
PublishPort=8443:8443

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-llm-live.container"
[Unit]
Description=Buddha-CMS Live Air-Gapped LLM (Ollama)
After=network-online.target

[Container]
ContainerName=cms-llm-live
Image=docker.io/ollama/ollama@sha256:<digest>
Network=cms-live-ai-internal.network
EnvironmentFile=%h/llm.env
Volume=cms-live-ollama-models.volume:/root/.ollama:Z
NoNewPrivileges=true
PodmanArgs=--memory=5632m --memory-swap=6144m --cpus=2.0

[Service]
Restart=always
RestartSec=5
TimeoutStartSec=900

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-api-live.container"
[Unit]
Description=Buddha-CMS Live Public Forms API
After=network-online.target

[Container]
ContainerName=cms-api-live
Image=ghcr.io/pjlammertyn/buddha-cms/api@sha256:<digest>
Pod=cms-live-pod.pod
EnvironmentFile=%h/api.env
Volume=%h/api_db:/data/db:Z,U
Volume=%h/forms:/site/forms:ro,Z,U
ReadOnly=true
NoNewPrivileges=true
PodmanArgs=--memory=64m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-bot-live.container"
[Unit]
Description=Buddha-CMS Live Isolated RAG Chat Bot
After=network-online.target cms-llm-live.service

[Container]
ContainerName=cms-bot-live
Image=ghcr.io/pjlammertyn/buddha-cms/bot@sha256:<digest>
Pod=cms-live-pod.pod
EnvironmentFile=%h/bot.env
Volume=%h/www/rag:/data/rag:ro,Z
ReadOnly=true
NoNewPrivileges=true
PodmanArgs=--memory=128m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-proxy-live.container"
[Unit]
Description=Buddha-CMS Live Nginx (Static + TLS Offloading + Routing)
After=network-online.target cms-api-live.service

[Container]
ContainerName=cms-proxy-live
Image=docker.io/library/nginx@sha256:<digest>
Pod=cms-live-pod.pod
Volume=%h/nginx.live.conf:/etc/nginx/conf.d/default.conf:ro,Z
Volume=%h/nginx-security-headers.conf:/etc/nginx/snippets/security-headers.conf:ro,Z
Volume=%h/certs:/etc/nginx/certs:ro,Z
Volume=%h/www:/usr/share/nginx/html:ro,Z
Volume=cms-live-nginx-logs.volume:/var/log/nginx:Z
Tmpfs=/var/cache/nginx:rw,noexec,nosuid
Tmpfs=/var/run:rw,noexec,nosuid
ReadOnly=true
NoNewPrivileges=true
HealthCmd=wget --no-check-certificate -q -O /dev/null https://127.0.0.1:8443/api/health
HealthInterval=30s
PodmanArgs=--memory=128m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-crowdsec-live.container"
[Unit]
Description=Buddha-CMS Live CrowdSec IPS
After=network-online.target cms-proxy-live.service

[Container]
ContainerName=cms-crowdsec-live
Image=docker.io/crowdsecurity/crowdsec@sha256:<digest>
Network=cms-live-edge.network
Environment=COLLECTIONS="crowdsecurity/nginx crowdsecurity/http-cve crowdsecurity/base-http-scenarios"
Volume=cms-live-nginx-logs.volume:/var/log/nginx:ro,Z
Volume=cms-live-crowdsec-db.volume:/var/lib/crowdsec/data:Z
Volume=cms-live-crowdsec-config.volume:/etc/crowdsec:Z
NoNewPrivileges=true
PodmanArgs=--memory=256m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
```

### Start Services

```bash
# If you previously started cms-llm-live manually to pull models, remove it first:
podman rm -f cms-llm-live 2>/dev/null || true

systemctl --user daemon-reload
systemctl --user restart cms-llm-live.service cms-api-live.service cms-bot-live.service cms-proxy-live.service cms-crowdsec-live.service
```

> **Upgrading Level 3 Quadlets:** Never use `:latest`. To upgrade a container, pull and verify the new `@sha256:<digest>`, update `Image=` in the corresponding `.container` unit, run `systemctl --user daemon-reload`, and restart that service.

> **Proxy & API Hardening Notes:** `cmd/api` and `cmd/bot` only honor `X-Forwarded-For` and `X-Real-IP` when the immediate peer IP belongs to `TRUSTED_PROXIES` (defaulting to loopback only `127.0.0.0/8,::1/128` when unset and failing closed on invalid input; use `none` if directly exposed, or explicitly list only your reverse-proxy / Podman network CIDRs), selecting the rightmost untrusted hop in `X-Forwarded-For`. `CF-Connecting-IP` is stripped at the bundled reverse proxies and ignored by default unless `TRUST_CF_CONNECTING_IP=true` is explicitly set (only when origin ingress is restricted to Cloudflare IPs). Both services also emit strict API security headers (`X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`), reject non-`application/json` `POST` payloads with `415`, enforce constant-time ALTCHA verification with canonical-signature replay tracking, rate-limit `/api/form-results*` before secret checking, and bound in-memory rate-limit/replay tables.

---

## 6. Enable CrowdSec Log Acquisition & Kernel-Level Banning

Configure CrowdSec to watch Nginx logs by adding `/etc/crowdsec/acquis.yaml` inside `cms-live-crowdsec-config`:

```yaml
filenames:
  - /var/log/nginx/access.log
  - /var/log/nginx/error.log
labels:
  type: nginx
```

Restart CrowdSec after adding `acquis.yaml` (`systemctl --user restart cms-crowdsec-live.service`).

To enforce bans at the kernel level (zero CPU overhead during floods), install the host firewall bouncer (`crowdsec-firewall-bouncer-nftables` on Linux) and generate a bouncer API key:

```bash
podman exec cms-crowdsec-live cscli bouncers add host-nftables
```

Add a custom scenario for repeated `/api/chat` `429` responses to auto-ban botnets for 4 hours after 10 rate-limit hits.

---

## 7. Verify, Logs & Troubleshooting

```bash
# Container & systemd status
podman ps
systemctl --user status cms-proxy-live.service cms-api-live.service cms-bot-live.service cms-llm-live.service

# Endpoint smoke checks via Live Nginx TLS proxy (:8443)
curl -ksI -H "Host: www.example.com" https://127.0.0.1:8443/
curl -ks  -H "Host: www.example.com" https://127.0.0.1:8443/api/health
# Reports "hybrid": true, "embedModel": "bge-m3", and "embedDims" when hybrid retrieval is active:
curl -ks  -H "Host: www.example.com" https://127.0.0.1:8443/api/chat/health

# Confirm Admin Studio and raw RAG index are NEVER exposed on Live (expect 404)
curl -sk -o /dev/null -w "admin: %{http_code}\n" -H "Host: www.example.com" https://127.0.0.1:8443/admin/
curl -sk -o /dev/null -w "rag:   %{http_code}\n" -H "Host: www.example.com" https://127.0.0.1:8443/rag/index.json

# Chat smoke test
curl -sk -X POST -H "Host: www.example.com" https://127.0.0.1:8443/api/chat \
  -H "Content-Type: application/json" \
  -d '{"question":"What are the visiting hours?"}'

# Live logs
journalctl --user -xeu cms-proxy-live.service
journalctl --user -xeu cms-api-live.service
journalctl --user -xeu cms-bot-live.service
podman logs -f cms-bot-live
```

---

## 8. Updating the RAG Index Zero-Downtime

Whenever content changes and CI Step 5 uploads the new `dist/rag/index.json`:

1. Replace `~/www/rag/index.json` atomically (`mv index.json.new index.json`).
2. Restart only `cms-bot-live` (`podman restart cms-bot-live` or `systemctl --user restart cms-bot-live.service`) — takes < 100 ms; `cms-llm-live` keeps the model warm in RAM and `cms-api-live` / static HTML stay untouched.
