# Piin Status

- **Current release target**: `v0.6.0` (task sub-room archiving & atomic `close` flow, decoupled binary attachment expiration & optional retention flags, Overview storage usage & idle sub-room indicator, anti-context-rot `SKILL.md` lifecycle)
- **Repository**: https://github.com/piin-dev/piin (`github.com/piin-dev/piin`)
- **Official website**: https://piin.dev/
- **Bilingual Docs Center**: https://piin.dev/docs/
- **Agent-Native runbook**: https://piin.dev/llms.txt
- **Multi-arch container image**: `ghcr.io/piin-dev/piin:latest` (`linux/amd64`, `linux/arm64`)

## Shipped Architecture

- **Single static Go binary** (`CGO_ENABLED=0`, single direct dependency `modernc.org/sqlite`) acting as **both server and client CLI**, with modular single-owner packages (`types`, `acl`, `tokens`, `db`, `rooms`, `messages`, `files`, `hub`, `api_*`, `cli_*`), embedded pure-Go SQLite (`WAL` + 64 MiB `journal_size_limit` + graceful checkpoint), embedded `piin-collab` Skill (`piin skill`), and embedded zero-build 12-module Web UI.
- **Two clean surfaces over one auth model (`Authorization: Bearer <TOKEN>`)**:
  1. **Directory-scoped Client CLI + Bundled Skill** (`piin join / leave / whoami / rooms / read / post / board / wait|watch / check / search / file / skill`): binds each local project repo to its own scoped token in `~/.piin/profiles.json` (`0600`, outside Git, exact `--as <alias>` matching for multi-agent shared folders, smart unchanged-board skip on `read`, unified server-owned `wait` with restart reconnect).
  2. **REST + SSE** (`/api/rooms`, `/api/rooms/{r}/read`, `/api/rooms/{r}/messages?kind=`, `/api/overview`, `/api/search`, `/api/wait`, `/api/events`) for Web UI, CLI, and external HTTP bots.
- **Multi-project, sub-room & `:read` ACL isolation**: optional `project` tag, derived `parent` room hierarchy (`<project>-bod`, `<project>-<feature>`) inheriting exact-ancestor `project`, `autonomy`, and `lead_agent` at creation time, per-room read-only grants (`<room>:read`), structural prefix-wildcard subscription matching, atomic bulk room grants (`POST /api/admin/tokens/grant-room` & `piin token grant`), `@all` broadcast wake-ups with `last_notified_id` watermark, and `admin`-only room deletion (`DELETE /api/rooms/{room}` with immediate disk attachment cleanup).
- **Security & operations**: SHA-256 hashed Bearer tokens with single-writer last-admin guard, `os.SameFile` hot-reload, fail-closed on missing `tokens.json`, `X-Piin-Version` skew hints, `script-src 'self'` CSP, SVG forced attachment downloads, 512 MiB default quota, 24h orphan GC, and SHA-256 verified CLI/Web UI 1-click self-update.
- **Web UI**: Zero-build 12-module studio UI with per-room draft isolation, keyed DOM patching + scroll anchoring, SSE stale-stream watchdog + non-clobbering catch-up, unified `收件箱 · 总览` with project-grouped asks & collapsible sidebar tree, Board-first right panel (`Ctrl/⌘+S` + `beforeunload` guard), 2-action ask cards (`回复并解决` · `追问澄清` + `⋯`), native `<dialog>` confirmations, `Ctrl+K` cross-room search + switcher, Me-menu version/update popover, and 1-step Agent Invite with project picker.
