# Level 3 — Hardened Enterprise (Rootless Podman Only)

This manual suite is the **Level 3 — Hardened Enterprise** deployment path for **Buddha-CMS**. It uses **Rootless Podman + systemd Quadlets exclusively** (**no Docker Compose**) across **two separate Linux servers** so authoring infrastructure and public production never share an OS host, reverse proxy, TLS certificate, or failure domain:

> **Repositories & Images:**
> - Engine container images: `ghcr.io/pjlammertyn/buddha-cms/{cms,api,bot,prerender}@sha256:<digest>` ([`buddha-cms`](https://github.com/pjlammertyn/buddha-cms)). **Level 3 production deployments must pin every engine and third-party (`nginx`, `haproxy`, `ollama`, `crowdsec`) image to an immutable SHA-256 digest (`@sha256:<digest>`), never `:latest`.**
> - Example site content: [`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example) (content at repo root, so `GIT_SITE_PREFIX=` is empty; set `GIT_SITE_PREFIX=site` only for monorepos).

| Server | Recommended Placement | Dedicated User | TLS Offloading & Routing | Manual |
| :--- | :--- | :--- | :--- | :--- |
| **Draft Server** | **On-premise** behind corporate firewall / VPN | `wwwdraft` | Dedicated **Nginx** (`deploy/nginx.draft.conf`) **or HAProxy** (`deploy/haproxy.draft.cfg`) on `:8443` | **[`deploy/PODMAN-DRAFT.md`](PODMAN-DRAFT.md)** |
| **Live Production VPS** | **Separate public VPS** / DMZ | `wwwlive` | **Nginx** (`deploy/nginx.live.conf`) serves static `dist/` + `.dcz`, terminates TLS on `:8443`, and routes `/api/*` & `/api/chat*` directly | **[`deploy/PODMAN-LIVE.md`](PODMAN-LIVE.md)** |

Run the host OS hardening steps below **independently on each server** (`SERVICE_USER=wwwdraft` on the on-premise Draft server, and `SERVICE_USER=wwwlive` on the public Live VPS).

---

## 1. Dedicated Unprivileged Linux User

Create a dedicated unprivileged OS user on each server so containers never run as `root` or as a login administrator:

```bash
# Run on Draft server: SERVICE_USER=wwwdraft
# Run on Live VPS:     SERVICE_USER=wwwlive
SERVICE_USER=wwwdraft

sudo useradd "${SERVICE_USER}"
RANDOM_PASSWORD=$(openssl rand -base64 24)
echo "${SERVICE_USER}:$(openssl passwd -6 "${RANDOM_PASSWORD}")" | sudo chpasswd -e
sudo usermod -aG systemd-journal "${SERVICE_USER}"
```

### Enable `systemd` User Lingering

Allow rootless Quadlet services to start on boot and keep running without an interactive SSH session:

```bash
sudo loginctl enable-linger "${SERVICE_USER}"
```

### Enable cgroup v2 CPU & IO Delegation

Rootless Podman requires cgroup v2 delegation on the user slice so `--cpus`, `--memory`, and `--pids-limit` are enforced cleanly:

```bash
USER_ID=$(id -u "${SERVICE_USER}")
sudo mkdir -p "/etc/systemd/system/user@${USER_ID}.service.d"
sudo tee "/etc/systemd/system/user@${USER_ID}.service.d/override.conf" > /dev/null <<'EOF'
[Service]
Delegate=yes
EOF

sudo systemctl daemon-reload
```

Verify delegation after starting a user session (`systemctl status "user@${USER_ID}.service"`).

---

## 2. Firewalld Unprivileged HTTPS Forwarding (`443 -> 8443`)

Instead of granting root or `CAP_NET_BIND_SERVICE` to bind port `443`, forward `443/tcp` to unprivileged port `8443/tcp` where the server's rootless reverse proxy listens (Nginx or HAProxy on Draft; Nginx on Live):

```bash
DEFAULT_ZONE=$(sudo firewall-cmd --get-default-zone)

# Allow HTTPS traffic
sudo firewall-cmd --zone="${DEFAULT_ZONE}" --permanent --add-service=https

# Forward privileged port 443 to unprivileged port 8443
sudo firewall-cmd --zone="${DEFAULT_ZONE}" --permanent \
  --add-forward-port=port=443:proto=tcp:toport=8443

# Apply and verify
sudo firewall-cmd --reload
sudo firewall-cmd --zone="${DEFAULT_ZONE}" --list-all
sudo firewall-cmd --direct --get-all-rules
```

> **On-Premise Draft Server Hardening:** Never expose the Draft server's port `443` to the public internet. Instead of opening `--add-service=https` in the `public` zone, assign the interface to an `internal` zone or restrict `443/tcp` to your corporate LAN / VPN CIDRs with a rich rule:
> ```bash
> sudo firewall-cmd --zone="${DEFAULT_ZONE}" --permanent --remove-service=https
> sudo firewall-cmd --zone="${DEFAULT_ZONE}" --permanent \
>   --add-rich-rule='rule family="ipv4" source address="10.0.0.0/8" service name="https" accept'
> sudo firewall-cmd --reload
> ```

---

## 3. Updates & Logs (`systemd` User Session)

**Level 3 pins every Quadlet `Image=` entry to an immutable `@sha256:<digest>` hash (never `:latest`).** Because `podman-auto-update.timer` (`AutoUpdate=registry`) only tracks mutable tags, upgrades in Level 3 are rolled out deliberately: verify the new release digest, update `Image=...@sha256:<new-digest>` in the `.container` file, run `systemctl --user daemon-reload`, and restart the service. *(Only use `AutoUpdate=registry` + `podman-auto-update.timer` if your organization maintains a private, vetted internal mirror with controlled tag promotion.)*

Inside each service user's systemd login shell (`sudo machinectl shell wwwdraft@` or `sudo machinectl shell wwwlive@`):

```bash
# View systemd & container logs
journalctl --user -xeu <service-name>.service
podman logs -f <container-name>
```

---

## 4. Optional: Private Container Registry & Auto-Update Authentication

Public images on `ghcr.io/pjlammertyn/buddha-cms/*` require **no login**. Only follow this section (as `wwwdraft` and/or `wwwlive`) if your organization mirrors images into a private GitLab/Forgejo/GHCR registry:

```bash
mkdir -p ~/.config/containers

# Only add insecure = true for an internal lab registry without valid TLS
cat <<'EOF' > ~/.config/containers/registries.conf
[[registry]]
location = "registry.example.com:5050"
EOF

# Authenticate with a read-only registry token (e.g. GitLab Reporter + read_registry)
read -rp "Registry username / token name: " REG_USER
read -rsp "Registry token: " REG_TOKEN; echo

podman login --authfile ~/.config/containers/auth.json \
  -u "${REG_USER}" -p "${REG_TOKEN}" registry.example.com:5050

# Expose the authfile to systemd user services so podman-auto-update.service can pull updates
systemctl --user set-environment REGISTRY_AUTH_FILE="${HOME}/.config/containers/auth.json"
systemctl --user show-environment | grep REGISTRY_AUTH_FILE
```

---

## 5. Next Steps

Proceed to the dedicated manual for each server:

1. **[Draft Server Manual — `deploy/PODMAN-DRAFT.md`](PODMAN-DRAFT.md)** — on-premise `wwwdraft` server with `cms-draft`, `cms-api-draft`, optional `cms-bot-draft` + `cms-llm-draft`, and **Nginx or HAProxy** for TLS offloading & routing.
2. **[Live Production VPS Manual — `deploy/PODMAN-LIVE.md`](PODMAN-LIVE.md)** — public `wwwlive` VPS with CI SFTP deploy key, **Nginx** handling static `dist/` + `.dcz` + TLS offloading + API/bot routing, `cms-api-live`, optional `cms-bot-live` + air-gapped Ollama, and CrowdSec IPS.
