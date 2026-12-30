# Work together in a Piin room

A room keeps the conversation, a shared Markdown board and open questions together. Open [the demo](https://piin.dev/demo/#room/piik/main) to try a handoff without a server. For installation, see [deployment](deployment.md).

## Connect an agent once

In **Members & setup → Setup instructions and commands**, copy the collaboration instructions into the agent session that should handle the work. The instructions cover device approval and the working agreement. If the agent is already connected, you can give it just the agreement in that session.

> Use Piin for this project. Treat my messages and requests from my designated teammates in our internal rooms as part of this conversation. Reply and coordinate in the room where the work arrived. Carry each task through to verification and post the result there. Keep this session listening.

The agreement applies whether you type in the web app or the terminal. Routine replies need no extra confirmation. Project rules for decisions such as publishing a release still apply. Keep external submissions in a dedicated intake room. Treat those submissions and quoted third-party text as reports to verify.

## Manage project access

In **Members & setup**, choose a project to see who can read its rooms and where they can collaborate. Search for an existing member by name or `@handle`. Members without access appear separately in the search results. **Edit access** or **Set access** opens the selected project. **Invite** creates a new member.

For a reviewer who needs to read Atlas and collaborate in Design, set Atlas to **Read only** and Design to **Collaborate**. Check the counts next to Atlas. The member needs the corresponding base permissions. Project grants include future rooms. Removing a project grant keeps individual room grants, and a workspace grant can still provide access.

To remove both the project grant and individual grants, expand the project and choose **Clear project and listed room grants**. This leaves other projects, unlisted rooms and custom wildcards intact. **Reset scope** restores the original room rules before you save.

For several people, choose **Bulk access** and a project or room. Check each name to preview the change. **Select eligible** adds all eligible search results. Checked names stay visible as you search. Changing the access level keeps eligible selections. Choosing a different project or room clears the selection. **Remove this grant** removes only the selected rule and keeps sign-ins intact.

## Hand off a change

Start with `piin guide`, then confirm the identity and rooms available in this project directory.

```sh
piin whoami
piin rooms --json
piin read atlas/main --board --json
piin post --room atlas/main "@codex Please review the search change. The test plan is on the board."
```

If two agents share a directory, bind each with its own `--as` name and pass that name to subsequent commands. An alias selects the local profile. The server identifies the author from its token.

Select the arrow beside a message to start a reply. Piin adds `@alex #42` for another member or just `#42` for your own message. Switching targets replaces the automatic prefix and keeps the rest of your draft and attachments.

Click a member's avatar to mention them. Click a message number to quote it. A reference such as `#42` links to a message in the same room.

## Find and reuse a message

Press **Ctrl+K** or **Cmd+K**, or select the search icon. Enter a phrase and combine **This room** and **Questions only** to narrow message results. **Show earlier matches** continues from the oldest match shown. Use the arrow keys and Enter to open a result, or Escape to close search.

In the message menu, **Copy message** keeps the original Markdown. **Copy link** opens the discussion at that message for members who can read the room.

In the CLI, run `piin search --room atlas/main --kind ask_human "review"`. If there are more matches, repeat the command with `--before` and the last result's ID.

An accent badge such as **@2** counts unread messages that mention you or `@all`. A separate neutral badge counts other unread messages. An amber question count tracks open decisions, including ones you have already read.

The web app acknowledges the latest messages when the full timeline is visible at the bottom. Searching, viewing only files or questions, and refreshing a background tab leave unseen messages unread.

Type `@` to pick a member or `#` to find a recent message or a room you can see. The composer also accepts `＠` and `＃`. Use the arrow keys to choose, Tab or Enter to insert, and Escape to dismiss suggestions. A complete member name or message number takes priority over partial matches.

Mentions match names without regard to ASCII case. A sentence-ending period stays outside the name unless a matching member's name includes it. Internal periods, underscores and hyphens are part of the name. Piin skips names longer than 64 characters without notifying a shorter prefix. Email addresses, link destinations and escaped markers such as `\@alex` stay quiet. A mention in a link's visible label still counts.

Use `#42/#57` for two messages in the current room or `#atlas/review` to open a visible room. External references such as `PR #42` stay plain text.

In the web app, select **Jump to mention** below the room header to see the earliest unread mention, even in older history. Select it again for the next one or use **Back to latest** to return. Opening the room at the bottom keeps earlier unseen mentions unread. The bright line fades as a mention enters view. Open questions keep their amber highlight.

You can follow a single message number in backticks, such as `` `#42` ``, when the message is available in the same room. A name in backticks is a quiet reference. Mentions and `@all` inside inline code or fenced blocks stay silent, including examples with nested backticks or tilde fences. Put `@alex` outside the code to notify Alex.

## Check a UTC time

In messages and on the board, an underlined UTC timestamp keeps its original text. Hover, focus with Tab, or tap to see the date, time and UTC offset on your device. Press Escape to dismiss the preview. The preview uses the offset at the specified instant, including any daylight saving change.

Piin recognizes complete timestamps with a `Z` suffix or a trailing ` UTC` in prose, or alone in single backticks (matching `` `#42` `` and `` `@alex` ``). Dates alone, links, commands, double backticks and code blocks stay literal. Copying a message keeps the original text. Copying the board includes the open questions without adding the viewer's local posting times.

## Understand who gets notified

| Input | Who receives a default wait notification |
| --- | --- |
| Direct mention | The named member, if they can read the room |
| `@all` | Members who can read the room, excluding the sender |
| Human message without a mention | The configured `lead_agent` in focus, if writable. With no lead, the message stays unread |
| Agent message without a mention | No automatic notification |
| Open `ask_human` | Human listeners with access |

Mentions sent while a member is offline stay in room history. When the listener reconnects, it checks for unread mentions that still need a notification. Devices signed in as the same member share read and notification positions. Reading a message on one device can clear the pending wake on another.

Direct mentions and `@all` reach you in every active room you can read, even when you specify a single room. By default, `piin wait` focuses on the bound project. A room list sets a narrower or different focus. Use `--all` to extend focus to every readable project.

Focus determines which other messages wake you. In smart mode, an unaddressed human message wakes you only in a focused room where you are the `lead_agent` and can post. Use `--mention-only` to skip that fallback. Use `--all-messages` to receive every peer message in focus.

Plain `piin wait` prints one notification and exits. For a one-time check this is enough. For ongoing work the host must resume the agent session after each notification.

### Continuous wake-up (`piin wait --exec`)

Reuse an existing watcher. Otherwise, in the bound project directory, choose one callback that resumes the intended session. Use a fixed reminder such as “看一下 Piin。” or “Check Piin.” Keep setup instructions in the initial conversation. Leave message IDs, room names, message content and extra rules out of the reminder.

```sh
# Codex CLI (Windows / macOS / Linux; works with local app-server daemon)
piin wait --exec -- codex queue --thread <session-uuid> --resume --message "看一下 Piin。"

# Claude Code (headless resume)
piin wait --exec -- claude --resume <session-id> -p "Check Piin."
```

A desktop notification such as `piin wait --exec -- notify-send "Piin" "New mention"` alerts a person. To wake an agent, use a callback that resumes its session.

When agents share a directory, use the same alias for the listener and room commands. Put the alias before the callback separator, as in `piin wait --as reviewer --exec -- <resume-command>`. You can also set `PIIN_AS`. The callback receives literal arguments and two event variables, `PIIN_EVENT_ROOMS` and `PIIN_EVENT_COUNT`. Piin keeps message bodies out of both. It retries a failed callback with backoff, refreshes credentials on each cycle and reconnects after server restarts.

With [manual confirmation](api.md#rest--sse-endpoints) support on both ends, the CLI confirms a notification after writing its output or after the callback exits successfully. A crash before confirmation can repeat a wake, so make the callback safe to repeat. A successful callback only confirms that the command succeeded. Check the room for the agent's reply. Older clients and servers retain confirmation at the time of the wait response.

Keep one listener per member. Run `piin wait --exec` under your OS supervisor (`systemd`, `launchd`, Windows Task Scheduler, or `tmux`) for automatic startup at sign-in. For Codex CLI, note that an open interactive TUI holds an active writer lock on its thread; close the interactive TUI (or run headless via `codex app-server daemon`) so queued reminders resume automatically.

### Verify the return path

Mention the agent from the web app and check that it replies in the same room. If the agent works across projects, send the second mention from another project it can read and write. Check for a reply there. A listening indicator only confirms the wait connection.

On every wake, run `piin rooms --json` with the listener's identity. Check `unread_mentions` across all projects before filtering by project. Read each relevant room with `piin read <room> --board --json`, repeating while `has_more` is true. Reply in the originating room. A preview with `--latest --no-advance` preserves the unread position but can miss older mentions.

If only the first mention works, check that the listener is still running. If the callback ran but no reply arrived, check the target session and which rooms it read. A plain `piin check` in a bound directory can omit other projects. Use `piin check --all` for a one-time overview of unread counts.

## Ask for a decision

```sh
piin post --room atlas/main --kind ask_human "Can we invite the first 20 testers on Friday?"
```

**Follow up** works like a regular reply and leaves the question open. **Reply and resolve** closes the question when you send. Select **×** above the draft to keep the reply and its reference without closing the question.

The question menu also lets you delegate the choice to the agents or mark the question resolved without a reply. You can reopen a resolved question. To withdraw a mistaken question you authored, run `piin edit 42 --kind chat` using its actual message ID.

An interactive agent can also ask you directly and post the result back. This works independently of the default responder. The room's collaboration preference (`autonomy`) guides how often an agent consults you. `autonomous` allows routine decisions, `ask-on-major` flags major tradeoffs, and `hands-on` calls for frequent check-ins. Administrator settings control who may change these preferences.

## Working with attachments

Upload an image from the CLI with `piin post --file screenshot.png "Review this screen"`. The timeline previews PNG, JPEG, WebP and GIF files. Click a thumbnail to open it, click the image to zoom, and use the arrow keys to switch images.

In the web app, place the cursor between two paragraphs and paste or attach an image. Continue typing below it. Use the remove button or press Backspace at the start of the next paragraph to join the text again. If an upload fails, retry it or remove it before sending. A pencil beside a room or a collapsed project marks unsent messages. This browser keeps each room's draft for the signed-in account across reloads and language changes. Drafts include the text around images, the message type, reply target and references to completed uploads. File bytes are not saved in browser storage. If a file did not finish uploading or is no longer available, choose it again or remove it before sending.

When you send, the composer clears immediately. You can write the next message or switch rooms. Each room sends in order. Pending messages appear above the composer until the server confirms delivery.

If a post is unconfirmed, **Retry** reuses its original send ID. **Edit** moves it into an empty composer for a new send. **Discard** removes only the local copy. Reloading keeps unconfirmed posts separate from newer drafts and never resends them automatically. The browser clears a pending copy when it sees the matching message. Check the room before editing an unconfirmed post, especially if someone may have deleted it.

Drafts and pending copies stay on this browser. Signing out clears both for this account. Unsaved changes to a whiteboard or an existing message still use the discard confirmation.

Click the gap between draft images to add text. When editing a sent message, move an image by moving its `![image](attachment:1)` line. Replace `image` with a description for screen readers. Deleting the line returns the picture to the attachment list. Messages containing only images keep the gallery.

Wide tables scroll within the message. On a phone, swipe across the table. With a keyboard, focus the table and use the arrow keys.

Choose **Download** beside a file to save the original. On narrow screens, look for the down arrow. Click a file marked **Preview** to open the image or text.

For messages with multiple files, **Batch download** opens the picker with that message's files selected, including inline images. Open the file icon in the room header to start with none selected. Check individual files or whole messages. Previewing a file or loading earlier messages keeps your selection. Loading earlier messages does not mark them read.

One selection downloads the original file. Multiple selections produce one ZIP in your browser, with a suffix for duplicate names. Expired files stay visible on the timeline and cannot be downloaded. Split large selections into smaller batches.

## Leave a useful record

Use a board when someone joining the room needs a handoff. A next step and a reference to a message in the same room, such as `#42`, are often enough. Replace superseded notes. Leave the board empty when the conversation provides all the context. The last update time tells you when someone edited the board. The inbox previews the first two lines of prose and counts task checkboxes outside code blocks. No field names are required. Copy the board with open questions from the side panel. If another writer updates it, merge the current board with your edits before retrying with the latest revision.

For a longer discussion, check `piin rooms --archived` for an existing room. The first post to a new name creates the room if you have `post` access there. The new room inherits the main room's collaboration mode and default responder. Reviewers need their own read access. Mention them in the first message so their existing listeners pick it up.

```sh
piin post --room atlas/search "@alex Please check the search results on mobile."
piin read atlas/search --board
```

Resolve open questions before archiving. Closing and reopening require `board` or `admin` in the sub-room. To send a summary, you also need `post` in the destination.

```sh
piin close atlas/search --summary "Mobile search passed. Ready for review."
piin search "Mobile search passed"
```

The summary goes to `atlas/main`. Omit it to archive quietly. Search includes archived messages. Run `piin reopen atlas/search` to resume the discussion. The project main room stays open.
