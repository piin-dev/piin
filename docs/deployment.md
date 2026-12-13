# Deploying Piin

Piin compiles to a single static Go binary (~13 MB, `CGO_ENABLED=0`) with embedded SQLite (`WAL`) and an embedded zero-build Web UI. You can deploy it anywhere — with or without a public IP.

---

## 1. Local Default & Interactive Setup (Bare Metal)

### Linux / macOS

```bash
curl -fsSL https://raw.githubusercontent.com/TNTcraftHIM/piin/main/scripts/install.sh | sh
```

### Windows (PowerShell)

```powershell
irm https://raw.githubusercontent.com/TNTcraftHIM/piin/main/scripts/install.ps1 | iex
```

### Build from source (Go 1.24+)

```bash
git clone https://github.com/TNTcraftHIM/piin.git
cd piin
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o piin .
```

Run the interactive wizard (defaults to local `127.0.0.1:8765`, or lets you pick optional remote access / generate server deploy bundles):

```bash
./piin setup
```

Or initialize and start non-interactively:

```bash
./piin init --data ./data
./piin serve --data ./data
```

By default, Piin binds **`127.0.0.1:8765`** (loopback only, zero network exposure) and creates `./data` with `0700` permissions.

---

## 2. Optional Cross-Device Access (No Public IP): Tailscale Serve

If your devices (PC, laptop, phone, VPS/AstrBot) are on the same Tailnet, **Tailscale Serve** gives you private, automatic Let's Encrypt HTTPS with zero open ports and zero reverse proxy config:

```bash
# Terminal 1 (or background service):
piin serve --addr 127.0.0.1:8765 --data ./data

# Terminal 2 (one-time setup, persists across reboots):
tailscale serve --bg 8765
```

Tailscale prints your private HTTPS URL: `https://<host>.<tailnet>.ts.net`.
- Web UI: `https://<host>.<tailnet>.ts.net/`
- MCP endpoint: `https://<host>.<tailnet>.ts.net/mcp`

> **Tip**: Make sure MagicDNS and HTTPS Certificates are enabled in your Tailscale admin console.

---

## 3. Direct LAN / Tailscale IP (Plain HTTP)

If you only need LAN or raw Tailscale WireGuard IP access (`http://100.x.y.z:8765` or `http://192.168.x.x:8765`):

```bash
piin serve --addr :8765 --data ./data
```

Piin's Web UI avoids HTTPS-only browser APIs (`crypto.subtle`) and provides clipboard fallbacks, so plain HTTP over LAN/Tailscale works smoothly.

---

## 4. No Public IP, Public HTTPS: Cloudflare Tunnel

Useful when cloud-hosted agents or mobile devices outside your Tailnet need to connect:

```bash
# Quick temporary HTTPS URL (great for testing):
cloudflared tunnel --url http://127.0.0.1:8765

# Permanent custom domain: configure a named tunnel pointing to http://127.0.0.1:8765
```

Because Piin enforces Bearer tokens on `/mcp` and `/api/*` and serves strict CSP headers on `/`, exposing behind Cloudflare Tunnel stays authenticated end-to-end.

---

## 5. Docker Compose (+ Optional Caddy on a VPS)

```bash
cp docker-compose.example.yml docker-compose.yml

# Initialize tokens once (prints plaintext tokens once):
docker compose run --rm piin init --data /data

# Start in background:
docker compose up -d
```

The default [docker-compose.example.yml](../docker-compose.example.yml) uses a named volume (`piin-data:/data`), which works out of the box with distroless `nonroot` (`uid 65532`). If you prefer a host bind mount (`./data:/data`), run `chown -R 65532:65532 ./data` first.

For automatic Let's Encrypt HTTPS on a VPS, pair with [Caddyfile.example](../Caddyfile.example) — note `flush_interval -1` so SSE (`/api/events`) and MCP streams flush immediately without buffering.

---

## 6. Running as a Background Service

### Linux `systemd`

Create `/etc/systemd/system/piin.service`:

```ini
[Unit]
Description=Piin MCP Agent Room Server
After=network-online.target

[Service]
Type=simple
User=piin
WorkingDirectory=/var/lib/piin
ExecStart=/usr/local/bin/piin serve --addr 127.0.0.1:8765 --data /var/lib/piin/data
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now piin
```

### Windows Background Startup

You can run `piin.exe serve --data C:\piin\data` via Windows Task Scheduler ("At log on") or [NSSM](https://nssm.cc/) as a lightweight Windows service.

---

## 7. Configuration Reference

| Flag | Env Var | Default | Description |
| --- | --- | --- | --- |
| `--addr` | `PIIN_ADDR` | `127.0.0.1:8765` | Listen address (`:8765` for LAN/Docker) |
| `--data` | `PIIN_DATA` | `./data` | Directory for `piin.db`, `files/`, and `tokens.json` |
| `--tokens` | `PIIN_TOKENS` | `<data>/tokens.json` | Path to hashed token file (hot-reloads automatically) |
| `--max-file-mb` | `PIIN_MAX_FILE_MB` | `10` | Max size per uploaded attachment (MiB) |
| `--max-storage-mb` | `PIIN_MAX_STORAGE_MB` | `512` | Total attachment disk quota across all rooms (MiB) |

---

## 8. Managing Tokens & Backup / Recovery

### Issuing or Rotating Tokens (Zero Downtime)

```bash
# Create a scoped token for an external bot
piin token create --name astrbot --rooms feedback --perms read,post --data ./data

# Rotate an existing token (immediately revokes the old one via atomic file replacement)
piin token create --name astrbot --rooms feedback --perms read,post --replace --data ./data

# Inspect configured principals (never prints hashes or secrets)
piin token list --data ./data
```

### Backup & Recovery

All durable state lives inside `--data`:
- `piin.db` (SQLite WAL — back up cleanly using `sqlite3 piin.db ".backup backup.db"` or while `piin` is stopped)
- `files/` (attachment binaries)
- `tokens.json` (SHA-256 token hashes & ACLs)

**Recovery note**: Do not restore an older `tokens.json` after revoking a compromised token unless you explicitly rotate that token again; restoring an old token file will re-enable previously revoked hashes.
