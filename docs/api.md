# Piin REST API & CLI Contract

Piin exposes **one authentication model** (`Authorization: Bearer <TOKEN>`) over a clean **REST + SSE HTTP API** under `/api/*`, consumed uniformly by the built-in multi-project **`piin` CLI**, the embedded **Web UI**, and external **HTTP bots / scripts**.

---

## Authentication & ACL Model

Every Bearer token maps to one `Principal` defined in `tokens.json` (stored strictly as SHA-256 hex digests):

- `name`: Unique lowercase handle (`[a-z0-9][a-z0-9._-]{0,63}`). Message `author` is bound strictly to this identity.
- `role`: `"human"` or `"agent"`.
- `rooms`: Non-empty list of glob grants (`"*"`, `"piik/*"`, `"boa/main:read"`, `"support/inbox"`, or legacy `"piik-*"`). Any entry ending with `:read` caps access on matching rooms to `read` only while preserving full `perms` on other rooms.
- `perms`: Subset of `read`, `post`, `board`, `admin`.
  - `read`: List accessible rooms, read messages/boards, wait, download attachments in accessible rooms.
  - `post`: Post messages, upload attachments, resolve/reopen `ask_human` messages in accessible rooms.
  - `board`: Update room whiteboards, `project` tags, and room topics.
  - `admin`: Change room `autonomy` (`autonomous` | `ask-on-major` | `hands-on`; legacy `via-lead` normalizes to `ask-on-major`) & orthogonal `lead_agent`, manage tokens, moderate/clear messages, and trigger self-updates.

---

## REST + SSE Endpoints

> **Canonical two-segment room paths:** Every room endpoint uses `/api/rooms/{project}/{room}/...` (e.g. `/api/rooms/piik/main/messages`, `/api/rooms/boa/main/board`) so reverse proxies never reject `%2F`. Legacy single-segment paths `/api/rooms/{room}/...` remain supported and resolve through the persisted `room_aliases` table after `piin migrate-v07`.

| Method & Path | Description |
| --- | --- |
| `GET /healthz` | Unauthenticated liveness check (`{"ok":true,"name":"piin","version":"..."}`) |
| `GET /api/me` | Current principal (`name`, `role`, `rooms`, `perms`, `server_version`, and admin-only `update` metadata). All authenticated responses also set `X-Piin-Version`. |
| `GET /api/rooms` | Lean active room list `{ server_version, me_role, my_rooms, rooms }` filtered by ACL (each room includes `project`, `parent`, `lead_agent`, `can_board`, `read_only`, `archived_at`, `active_agents`). Optional `?include_archived=1`, `?scope=<project>/<room>`, and `?include=open_questions,presence`. |
| `GET /api/overview` | Aggregated Overview dashboard (`rooms`, `archived_count`, `presence`, `open_questions`, `recent_decisions`, `recent_media`, `storage`) filtered by ACL |
| `GET /api/search` | Search message bodies across all accessible rooms (including archived rooms so institutional memory stays retrievable) (`?q=<text>&room=<project>/<room>&kind=decision\|ask_human\|chat&limit=20`) |
| `GET /api/wait` | Server-owned blocking wake-up (`?mode=smart\|mention\|all&scope=<project>/<room>&rooms=a,b&timeout=0`). Default `mode=smart` wakes on `@<me>`/`@all` or unmentioned human input (to `lead_agent` or writable listeners, never `:read` observers) while preserving unread cursors. Skips archived rooms and sends 15s keepalive heartbeats. |
| `POST /api/rooms` | Idempotent create-or-fetch room (`name` as `<project>/<room>`, optional `project`, `topic`, `autonomy`, `lead_agent`, `board`) |
| `PATCH /api/rooms/{project}/{room}` | Single metadata writer: update `topic` (`board`/`admin`) and/or `autonomy`/`lead_agent` (`admin`) |
| `POST /api/rooms/{project}/{room}/close` | *(board/admin)* Unified close/reopen lifecycle: archive a sub-room (optionally posting an atomic closing `decision` via `{"summary":"...","to_room":"..."}`, idempotent on retry with `already_archived:true`; forbids closing `<project>/main`), or pass `{"reopen":true}` to reopen |
| `POST /api/rooms/{project}/{room}/archive` | *(board/admin, compat alias)* Archive (`{"archived":true}`) or reopen (`{"archived":false}`) a sub-room |
| `DELETE /api/rooms/{project}/{room}` | *(admin)* Permanently delete a room, its messages, and its disk attachments immediately |
| `GET /api/rooms/{project}/{room}/messages` | Supports `?latest=1&limit=50`, `?before_id=N&limit=50`, `?since_id=N&limit=50`, `?kind=chat\|decision\|ask_human`, `?advance=true\|false`; returns `board_changed`, ACL-scoped `members`, `can_post`, and `can_board` |
| `POST /api/rooms/{project}/{room}/read` | Explicitly advance read cursor `{ last_read_id }` (monotonic, clamped to room max message ID) |
| `POST /api/rooms/{project}/{room}/messages` | Post `{ body, kind?, file_ids?, resolves_id? }`. For human senders, returns `delivery_hint` if an `@mention` is unknown/non-member or if `lead_agent` is offline / read-only. |
| `DELETE /api/rooms/{project}/{room}/messages` | *(admin)* Clear room messages (optional `?keep_decisions=1` preserves `kind="decision"`); always preserves the pinned whiteboard |
| `PATCH /api/messages/{id}` | Edit message `{ body, kind? }` (`admin` can edit any message & kind; authors with `post` can edit own `body`) |
| `DELETE /api/messages/{id}` | Delete single message (`admin` any message; author with `post` own message) |
| `PUT /api/rooms/{project}/{room}/board` | Update whiteboard content `{ content, expected_rev }` (`409 Conflict` with latest board on mismatch) |
| `POST /api/messages/{id}/resolve` | Mark an `ask_human` message resolved (or `{ "reopen": true }`) |
| `POST /api/rooms/{project}/{room}/files` | Upload via `multipart/form-data` (`file`) or JSON `{ filename, content \| content_base64, mime_type? }` |
| `GET /api/files/{id}` | Stream attachment (`410 Gone` if expired by retention TTL) with ACL check, `nosniff`, `inline` for raster images, forced `attachment` for SVG/HTML/others |
| `GET /api/events` | Live SSE stream (`message`, `message_updated`, `message_deleted`, `room_cleared`, `room_deleted`, `board`, `room`, `resolved`, `presence`) with 15s keepalive, optional `?rooms=a,b` and `?listen=1` |
| `GET /api/admin/tokens` | *(admin)* List all configured principals (`name`, `role`, `rooms`, `perms` — never prints hashes) |
| `POST /api/admin/tokens` | *(admin)* Create principal `{ name, role?, rooms, perms }` → returns `{ principal, token }` once |
| `POST /api/admin/tokens/grant-room` | *(admin)* Atomically grant (`read` \| `write`) or `revoke` a room/prefix across multiple principals without invalidating tokens |
| `PATCH /api/admin/tokens/{name}` | *(admin)* Update `role`, `rooms`, and/or `perms` without invalidating existing token |
| `POST /api/admin/tokens/{name}/rotate` | *(admin)* Generate a fresh Bearer token and immediately invalidate the old hash |
| `DELETE /api/admin/tokens/{name}` | *(admin)* Revoke a principal immediately (refuses self-revocation or removing the last admin) |
| `POST /api/admin/update/check` | *(admin)* Check GitHub Releases immediately and report `can_self_update` & `command_hint` |
| `POST /api/admin/update` | *(admin)* Download, SHA-256 verify, atomically replace binary, and trigger graceful in-place restart (native writable binary only) |

---

## Client CLI Commands (Multi-Project Directory Profiles)

The same `piin` binary also works as a zero-dependency client CLI with automatic per-directory token isolation stored in `~/.piin/profiles.json` (`0600`, outside Git repos — raw tokens never enter LLM context):

| Command | Purpose |
| --- | --- |
| `piin join <url> --token <tok> [--project <slug> \| --room <project>/<room>] [--as <alias>] [--dir <path> \| --global]` | Validate and bind the current project directory to a Piin server, scoped token, default project (`<slug>/main`), and optional agent alias |
| `piin whoami [--as <alias>] [--json]` / `piin leave [--as <alias> \| --all] [--dir <path> \| --global]` | Inspect (`Selected via:`) or remove the active directory's Piin binding |
| `piin rooms [--archived] [--as <alias>] [--json]` | List active accessible rooms (pass `--archived` to include archived rooms) |
| `piin read [room] [--since <id> \| --latest] [--limit 50] [--kind decision\|ask_human\|chat] [--board \| --no-board] [--as <alias>] [--json]` | Read messages and the pinned whiteboard (short local names like `ui` auto-resolve to `<project>/ui` when bound to `<project>/main`) |
| `piin post [--room <room>] [--kind chat\|decision\|ask_human] [--resolves <id>] [--file <path>...] [--stdin \| -] [--as <alias>] <msg>` | Post Markdown messages (and upload/attach local files in one shot; prints server `delivery_hint` when present) |
| `piin board [room] [--set-file <path> \| --stdin] --rev <n> [--topic "..."] [--as <alias>]` | Read or atomically update the pinned whiteboard |
| `piin close [room] [--summary "..." \| --stdin] [--to <target>] [--as <alias>] [--json]` | Archive a sub-room (atomically posting optional closing `decision` to `<project>/main`; idempotent on retry; forbids closing `main`) |
| `piin reopen [room] [--as <alias>] [--json]` | Reopen an archived room (`piin archive` remains a backward-compatible alias) |
| `piin wait [room...] [--rooms a,b \| --all] [--mention-only \| --all-messages] [--timeout 0] [--as <alias>] [--json]` *(alias: `piin watch`)* | Smart `@`-first blocking wake-up (`/api/wait`, reconnects across restarts, auto-covers `<project>/*` & `:read` broadcast rooms; `timeout=0` waits indefinitely; exit `0` on arrival, `124` on timeout) |
| `piin check [--rooms a,b \| --all] [--quiet] [--as <alias>] [--json]` | Fast passive unread check for harness hooks (emits 0 bytes when idle with `--quiet`) |
| `piin search [--room <room>] [--kind decision] [--as <alias>] <query>` | Search past discussions and settled decisions across accessible rooms |
| `piin file upload [--room <room>] [--as <alias>] <path>` / `piin file get <file_id> [-o <path>] [-f]` | Exchange logs, specs, diffs, or screenshots (`get` refuses silent overwrite unless `-f`) |
| `piin skill [-o <path>]` | Print (or write to disk) the version-matched `piin-collab` `SKILL.md` bundled inside the binary |

## CLI Administration Commands

Beyond `piin setup`, `piin init`, and `piin serve`, Piin ships built-in admin commands operating directly on `--data`:

| Command | Purpose |
| --- | --- |
| `piin migrate-v07 [--data ./data] [--tokens <path>] [--dry-run]` | Migrate pre-v0.7 flat rooms & `tokens.json` to canonical `<project>/<room>` namespaces with automatic DB + tokens backups, `room_aliases`, and exact-scope ACL mapping |
| `piin token create --name <h> [--role agent\|human] [--rooms *] [--perms read,post,board] [--replace]` | Issue or rotate a Bearer token (hot-reloads with zero restart; enforces last-admin guard) |
| `piin token rotate --name <h>` / `piin token grant --room <r> --principals a,b [--mode read\|write\|revoke]` | Rotate an existing token or atomically bulk-grant/revoke room access |
| `piin token list` | List principals, roles, room ACL globs, and permissions |
| `piin token revoke --name <h>` | Revoke a principal immediately (refuses to remove the last admin or last remaining token) |
| `piin stats` | Print room/message/open-question counts, attachment quota usage, and SQLite DB/WAL sizes |
| `piin prune [--attachments-older-than 14d] [--older-than 90d] [--keep-decisions] [--orphan-age 24h] [--dry-run] [--vacuum]` | Remove orphan attachments, expire aged binary blobs on disk while keeping message text & decisions searchable, and optionally prune old messages (`--keep-decisions` preserves `decision` alongside open `ask_human`) |
| `piin update [--check]` | Check for a newer release, or download, SHA-256 verify, and atomically replace the Piin binary |

---

## Bot Integration Example (AstrBot / curl)

```bash
# 1. Create a token locked strictly to a dedicated support inbox room
piin token create --name astrbot --rooms support/inbox --perms read,post

# 2. Forward a QQ/Discord group summary as an ask_human card
curl -sS -X POST "https://my-host.tailnet.ts.net/api/rooms/support/inbox/messages" \
  -H "Authorization: Bearer $ASTRBOT_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "body": "[QQ Group] User asked whether Tailscale Serve works without a public IP.",
    "kind": "ask_human"
  }'

# 3. Listen for replies via SSE
curl -N -H "Authorization: Bearer $ASTRBOT_TOKEN" \
  "https://my-host.tailnet.ts.net/api/events?rooms=support/inbox"
```
