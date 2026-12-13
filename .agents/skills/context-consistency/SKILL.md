---
name: context-consistency
description: >
  Trace shared meanings and owners across Piin code, MCP tools, REST/SSE API,
  Web UI, CLI, docs and landing site. Use for cross-surface consistency work,
  recurring sibling-path defects or audits; not every isolated edit.
---

# Context Consistency · Piin

## Scope And Sources

Read the user's latest decisions and the owning contract ([AGENTS.md](../../../AGENTS.md),
[docs/api.md](../../../docs/api.md), [docs/deployment.md](../../../docs/deployment.md)).
Keep desired rules, current implementation and verified behavior distinct.

## Trace Shared Meanings Across Surfaces

When a contract or concept spans multiple surfaces in Piin (for example `autonomy`,
`kind`, `expected_rev`, room ACLs, cursor advancement, attachment quotas, or
deployment commands), trace every producer and consumer together:

1. **SQLite store** (`internal/piin/store.go`) — canonical invariants & state transitions
2. **Auth & ACL** (`internal/piin/auth.go`) — principal identity, glob matching & permissions
3. **MCP tools** (`internal/piin/mcp.go`) — tool schemas, instructions & error mapping
4. **REST + SSE HTTP** (`internal/piin/server.go`) — endpoints, status codes, headers & streams
5. **Web UI** (`internal/piin/ui/*`) — rendered states, optimistic/busy flows, SSE patching & copy
6. **CLI, docs & site** (`main.go`, `README.md`, `docs/*`, `site/*`, `skills/piin-collab/SKILL.md`)

Check timing as well as steady appearance: initial load, concurrent updates,
reconnect catch-up, revocation/failure, and cleanup.

## Correct The Owning Boundary

Fix defects at the owning boundary first (typically `store.go` or `auth.go`),
then align all reachable consumers and remove stale or contradictory copy/flags.
Verify the full producer-to-consumer flow with `go test -v -count=1 ./...` and
browser inspection when UI surfaces are affected.
