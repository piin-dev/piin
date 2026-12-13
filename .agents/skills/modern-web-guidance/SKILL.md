---
name: modern-web-guidance
description: >
  Apply current Web platform guidance to Piin browser capability, accessibility,
  responsive layout, overlay, interaction and performance work. Consult matching
  guides when choosing an implementation or investigating browser behavior;
  not for routine copy edits, backend work or unrelated tooling.
license: Apache-2.0
metadata:
  source: GoogleChrome/modern-web-guidance
---

# Modern Web Guidance · Piin

Adapted from [GoogleChrome/modern-web-guidance](https://github.com/GoogleChrome/modern-web-guidance).
[UPSTREAM.md](./UPSTREAM.md) records the reviewed revision and license.

Use this alongside [Unslop](../unslop/SKILL.md): this skill selects native Web
platform primitives and checks browser behavior; Unslop reviews composition and
visual hierarchy.

## Relevant Platform Patterns

When working on `internal/piin/ui/` or `site/`, prefer native Web platform
primitives from the [reviewed guide directory](https://github.com/GoogleChrome/modern-web-guidance/tree/4dd968349e54ca45a05dd5c818fb035c9054b022/skills/modern-web-guidance/guides):

- **Modals & overlays**: native `<dialog>` + `showModal()`, native `popover` with
  viewport-clamped positioning, `inert` on background during drawers/sheets, and
  layered `Escape` dismissal with focus return.
- **Forms & IME input**: native `<form>` with password-manager `autocomplete`,
  IME-safe `Enter` submit (`!e.isComposing && e.keyCode !== 229`), and explicit
  `[hidden] { display: none !important; }` safety.
- **Theming & responsiveness**: `light-dark()` + `color-scheme: light dark`
  (zero FOUC), `100dvh`, `env(safe-area-inset-bottom)`, `pointer: coarse` 44px
  touch targets, and `prefers-reduced-motion`.
- **Plain-HTTP LAN/Tailscale resilience**: never require `crypto.subtle` or
  HTTPS-only clipboard APIs without a fallback, and keep Bearer tokens out of
  URLs/query strings.

## Verify At The Boundary

Verify keyboard navigation, focus rings (`:focus-visible`), ARIA names/states,
touch targets, and SSE/blob lifecycle cleanup in a real browser across desktop
and mobile viewports.
