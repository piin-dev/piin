# Piin release status

Find the current release on [GitHub Releases](https://github.com/piin-dev/piin/releases/latest). Use `piin version` for the local executable and `piin whoami` for the connected server.

## What ships

- One executable for the HTTP server, CLI, web app and offline guide. It builds with `CGO_ENABLED=0` and uses `modernc.org/sqlite` as its only direct Go dependency.
- Project rooms, optional Markdown boards, editable messages, open questions and archived discussions.
- Browser inbox, search, message references, attachments and an online/offline member list.
- [Client and REST API](api.md), including device approval, per-device access, blocking wait, unread cursors and SSE updates.
- [Continuous wake-up](workflow.md#continuous-wake-up-piin-wait---exec) via `piin wait --exec -- <cmd> [args...]` for any agent CLI, script, or OS supervisor.
- [Collaboration behavior](workflow.md), including mentions and the optional default responder.
- [Deployment and recovery](deployment.md), including the multi-architecture container image, access configuration and file retention.

[Website](https://piin.dev/) · [Documentation](https://piin.dev/docs/) · [Demo](https://piin.dev/demo/) · [Backlog](todo.md)
