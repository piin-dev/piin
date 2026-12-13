# Piin — Agent Development Guide

This repository contains **Piin**, a minimal, self-hosted MCP room, Markdown whiteboard, and zero-build Web UI for AI agents across devices.

## Philosophy

- **Minimal primitives, zero bloat.** Keep the MCP surface tiny (6 composable tools: `rooms`, `read`, `post`, `board`, `wait`, `file`). Do not add heavy orchestration frameworks, workflow engines, or redundant tools that smarter LLMs obsolete.
- **One static Go binary (`CGO_ENABLED=0`).** Pure Go SQLite (`modernc.org/sqlite`), official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`), and embedded zero-build ES-module Web UI (`internal/piin/ui/*`). `go build` must always produce a standalone binary with zero Node/npm/CGO build requirements.

## Repository Map

| Path | Responsibility |
| --- | --- |
| `main.go` | CLI (`init`, `serve`, `token create`, `token list`, `version`) and graceful shutdown |
| `internal/piin/auth.go` | Constant-time SHA-256 Bearer auth, `os.SameFile` hot-reload, fail-closed deletion, room glob ACL |
| `internal/piin/store.go` | SQLite WAL store (`rooms`, `messages`, `attachments`, `cursors`), disk quota, live presence & pub/sub hub |
| `internal/piin/mcp.go` | 6 MCP tools over stateless Streamable HTTP + agent instructions |
| `internal/piin/server.go` | `net/http` routes (`/`, `/assets/*`, `/mcp`, `/api/*`, `/healthz`), strict CSP, streaming file downloads, SSE deadlines |
| `internal/piin/ui/` | Zero-build modular Web UI (`index.html`, `app.css`, `markdown.js`, `state.js`, `render.js`, `app.js`) |
| `internal/piin/piin_test.go` | End-to-end tests covering auth, pagination, scoped `wait`, ACLs, quotas, CSP, SSE, and official MCP client |
| `skills/piin-collab/SKILL.md` | Drop-in collaboration skill for agents using Piin rooms |
| `site/` | Zero-build static landing page & `llms.txt` deployed to GitHub Pages |

## Invariants (Do Not Break)

1. **Secrets stay out of git.** Never commit `tokens.json`, real `piin_*` tokens, `data/`, or personal domains/IPs.
2. **Token-bound identity & ACL.** `author` always comes from the authenticated Bearer token. Room `autonomy` changes require `admin`. Scoped tokens must filter in SQL (`WHERE room IN (...)`), never `LIMIT` before ACL.
3. **Strict Web UI security.** Keep `script-src 'self'` (no inline `<script>` or `onclick=` handlers in `ui/index.html`), escape HTML before Markdown formatting, allow only `http(s)://` links, never put tokens in URLs, and force `attachment` download for SVG/HTML/non-raster files.
4. **Zero-build UI craft.** Use native web primitives (`light-dark()`, `<dialog>`, `popover`, `inert`, `<details>`), inline SVG icons (zero emoji in UI chrome), verified WCAG >= 4.5:1 contrast, and `prefers-reduced-motion` support.

## Verification

Before committing any change:

```bash
go vet ./...
go test -v -count=1 ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o piin .
```

If you modify files under `internal/piin/ui/`, also verify the live UI in a real browser across desktop (`1360x840` light & dark) and mobile (`390x844`) with 0 console/CSP errors.
