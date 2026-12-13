---
name: ponytail
description: >
  Choose the smallest coherent implementation for Piin coding, code review,
  refactoring and implementation design, including dependency choices.
  Also use when Ponytail or YAGNI is requested; not for ordinary prose or status.
license: MIT
---

# Ponytail · Piin

Reduce what Piin must own while delivering the complete requested experience.
[UPSTREAM.md](./UPSTREAM.md) records the repo adaptation and license.

## Understand The Responsibility

Read the affected owner and actual flow before choosing a solution. Establish
the user outcome, state/resource lifetime and consumers that must keep working.
For a bug, trace where the incorrect fact or action first arises and check
sibling callers (e.g. MCP tool vs REST handler vs Web UI). Correct that
boundary instead of adding a guard to each symptom.

## Choose The Smallest Coherent Design

Use this order to find a sufficient solution, not as a mandatory research tour:

1. Remove speculative additions that the requested outcome does not need.
2. Reuse the existing owner, helper or native primitive when its semantics and lifetime fit.
3. Prefer Go standard library, SQLite, and native Web platform APIs (`<dialog>`, `popover`, `light-dark()`, ES modules).
4. Use a mature dependency only when it reduces total ownership more than custom code (e.g. `modelcontextprotocol/go-sdk`, `modernc.org/sqlite`).
5. Implement the remaining behavior in a cohesive module with a narrow interface.

Compare user effort, state, dependencies and maintenance, not just line or file
count. A larger correction is justified when it removes competing writers or
finishes the affected flow. Preserve useful provenance and required license
notices when adapting or removing replaced paths.

## Verify And Finish

Verify the requested behavior at the affected boundary using `go vet ./...`,
`go test -v -count=1 ./...`, and rendered browser checks for UI changes; a test
for each branch or helper is not the goal.
[Stop That Shit](../stop-that-shit/SKILL.md) keeps verification proportionate.
Check the result against the intended experience and remove unnecessary additions.
