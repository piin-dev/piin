# Testing the Piin workspace

Build Piin from the checkout under test. The browser checks start a disposable loopback server with synthetic users and data. They ignore existing Piin profiles and stop the server when finished. Node.js and Playwright are needed only for this developer check.

Run these commands in a shell with the `playwright` package available to Node. You can point `NODE_PATH` at a separate tools directory containing the package. Install the browser engines with the matching Playwright CLI. For a system Chrome build, set `AGENT_BROWSER_EXECUTABLE_PATH` to its executable.

```sh
CGO_ENABLED=0 go build -trimpath -o /tmp/piin-ui .
node scripts/check-ui.cjs /tmp/piin-ui --sweep
PIIN_UI_BROWSER=firefox node scripts/check-ui.cjs /tmp/piin-ui
PIIN_UI_BROWSER=webkit node scripts/check-ui.cjs /tmp/piin-ui
```

On Windows pass the path to the built `.exe`. Set `PIIN_UI_REPORT` to an output directory outside the repository to keep screenshots and a JSON list of failures.

The default matrix checks English and Chinese, both themes, touch and mouse layouts, compact and wide windows, landscape sizes and both sides of the pane breakpoints. The optional sweep also measures the English light conversation at every integer width from 320 through 2560 CSS pixels, at a fixed height of 844 pixels.

For a faster feedback cycle, use `--interactions-only` to skip the layout matrix. The interaction suites exercise drafts, delayed navigation, board conflicts, read-only access, search recovery, long mentions, code references, wide tables and images inserted between paragraphs.

## Check the design against the workspace

Open [the interface handbook](design.html) directly from the checkout. Pick a control to see its CSS classes, dimensions and intended use. Toggle the alignment guides, compare a first message with a follow-up and resize across the touch breakpoint. Try the example dialog with an empty field and close it with Escape.

The browser matrix checks header baselines, both composer edges, text alignment, button targets and control radii against the shared CSS values. When a new layout needs an exception, record the constraint and the affected state in the handbook, then add a check for that state. The website imports `docs/design.html` and its styles through `scripts/sync-ui.mjs` in the website repository.

Check the actual keyboard, selection, gestures and safe areas on mobile hardware before relying on emulation for a device-specific change. The keyboard case in the script simulates a change in visible height.
