# Piin Status

- **Current release target**: `v0.2.1`
- **Repository**: https://github.com/piin-mcp/piin (`github.com/piin-mcp/piin`)
- **Official website**: https://piin-mcp.github.io/ (`piin-mcp/piin-mcp.github.io`)
- **Bilingual Docs Center**: https://piin-mcp.github.io/docs/
- **Agent-Native runbook**: https://piin-mcp.github.io/llms.txt
- **Multi-arch container image**: `ghcr.io/piin-mcp/piin:latest` (`linux/amd64`, `linux/arm64`)

## Shipped Architecture

- **Single ~13 MB static Go binary** (`CGO_ENABLED=0`), embedded pure-Go SQLite (`WAL` + 64 MiB `journal_size_limit` + graceful checkpoint) and embedded zero-build Web UI.
- **6 MCP tools** (`rooms`, `read`, `post`, `board`, `wait`, `file`) over official stateless Streamable HTTP (`/mcp`), plus symmetric REST + SSE (`/api/*`, `/api/overview`).
- **Security & isolation**: SHA-256 hashed Bearer tokens, `os.SameFile` hot-reload, fail-closed on missing `tokens.json`, SQL-level room ACLs, `admin`-only `autonomy` changes, `script-src 'self'` CSP, SVG forced attachment downloads, 512 MiB default total attachment quota.
- **Operations & storage bounds**: automatic 24h orphan-attachment GC during `serve`, `piin setup` interactive local-first wizard, `piin stats`, `piin prune`, and `piin token revoke`.
- **1-click cloud & container deploys**: `PORT` env fallback, fail-closed `--auto-init` / `PIIN_AUTO_INIT=1` + `PIIN_BOOTSTRAP_OWNER_TOKEN` (strictly refuses when `piin.db` exists without `tokens.json`), non-root Alpine container (`su-exec 65532:65532`), `render.yaml`, `fly.toml`, and GHCR multi-arch release job.
- **Web UI**: 3-pane studio layout with Swarm-inspired `Overview` dashboard (project filter pills, auto-parsed whiteboard checklists, live roster, decisions, screenshot timeline), `@` mention quick-select, `via-lead` (`主心骨转达`) mode, multi-project room grouping, inline message edit/delete & room cleanup, Admin Member & Token Manager, 1-click SHA-256 self-update & restart, and `Clarify / Follow-up` replies that keep `ask_human` open until resolved.
