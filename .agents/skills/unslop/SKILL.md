---
name: unslop
description: >
  Design, review or polish material Piin UI surfaces (Web UI and GitHub Pages site)
  through product-specific visual hierarchy, grouping and real rendered states.
  Use for visual design, redesign and UI polish, not routine backend work or prose-only edits.
license: CC-BY-4.0
metadata:
  author: Damir Sokolovsky
---

# Unslop · Piin

Adapted from Unslop by Damir Sokolovsky ([@heydamir](https://x.com/heydamir)).
[UPSTREAM.md](./UPSTREAM.md) retains the pinned source and license.

## Start From The Product

Read the affected flow and its existing UI modules (`internal/piin/ui/*` or `site/`),
then view the actual rendered screen. Establish what the owner is doing (observing
agents, resolving an `ask_human` card, editing the whiteboard, adjusting autonomy),
the main content, supporting actions and state owners before adjusting details.

## Compose The Whole Screen

Give the current task a clear centre of attention. Judge the left navigation rail,
center conversation column, right whiteboard/settings panel, and composer together
across desktop, tablet and mobile viewports.

- Group by meaning, scope and frequency: `ask_human` (filled amber card) >
  `decision` (sage left rule) > `chat` (quiet flat row). Proximity must reflect
  real object ownership.
- Keep navigation and chrome quiet enough for meaningful conversation and board
  content to lead.
- Reuse Piin's semantic tokens (`light-dark()` warm studio paper / obsidian ink,
  vermilion pin accent, verified WCAG >= 4.5:1 text & >= 3:1 control contrast)
  and unified 1.5px stroke SVG icon sprite (zero emoji in UI chrome).

## Check The Real Result

Render representative empty, active and crowded states with plausible sample data.
Inspect both light and dark modes independently, plus mobile (`390px`) drawer/sheet
transitions, keyboard focus rings, modals, popovers and `prefers-reduced-motion`.
Fix concrete hierarchy, alignment and contrast problems together, confirm the
rendered result in a real browser, then stop when it works.
