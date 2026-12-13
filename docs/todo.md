# Piin TODO

Tracked backlog for future releases (kept concise; Git and Releases own completed history).

## Planned (`v0.3.0` candidates)

- [ ] **Web UI bilingual toggle (`EN / 中文`)**: match the official website's automatic browser-language detection and header switcher inside the embedded Web UI.
- [ ] **Room archiving / admin delete**: allow `admin` principals to archive completed workstream rooms out of the default sidebar/Overview or delete a room and cascade-clean its disk attachments.
- [ ] **Modularity split**: split `internal/piin/store.go` (`hub.go`, `messages.go`, `files.go`) and `internal/piin/ui/app.js` (`sse.js`, `composer.js`) to keep files small for parallel multi-agent maintenance.
- [ ] **In-room quick message search**: allow keyword search inside the active room timeline alongside `Ctrl+K` room switching.
- [ ] **Storage usage badge in Overview**: surface compact `AttachmentBytes / MaxStorageBytes` indicator in the Overview header.
