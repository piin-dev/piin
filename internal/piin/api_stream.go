package piin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// handleWait is the server-owned blocking wake endpoint for CLI & bots.
// Supports rooms=, scope=, mention=1, and uncapped timeout=0 (forever), flushing a single
// valid-JSON leading space every 15s during long waits so reverse proxies stay open cleanly.
func (a *api) handleWait(w http.ResponseWriter, r *http.Request, p *Principal) {
	q := r.URL.Query()
	var rooms []string
	if raw := strings.TrimSpace(q.Get("rooms")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if part = strings.TrimSpace(part); part != "" {
				rooms = append(rooms, part)
			}
		}
	}
	scope := strings.TrimSpace(q.Get("scope"))
	strict := q.Get("strict") == "1" || strings.EqualFold(q.Get("strict"), "true")
	mention := q.Get("mention") == "1" || strings.EqualFold(q.Get("mention"), "true")
	mode := NormalizeWaitMode(q.Get("mode"), mention)
	if mode == "" {
		writeJSONError(w, http.StatusBadRequest, "invalid mode (expected smart | mention | all)")
		return
	}

	timeoutSec := 25
	if raw := strings.TrimSpace(q.Get("timeout")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid timeout (expected >= 0 seconds; 0 = wait indefinitely)")
			return
		}
		timeoutSec = v
	}

	// Validate room/scope ACLs up front before committing a streaming 200 OK header.
	resolvedRooms, err := a.store.ResolveWaitPatterns(p, rooms, scope)
	if err != nil {
		handleStoreError(w, err)
		return
	}

	opts := WaitOptions{
		Rooms:       resolvedRooms,
		Strict:      strict,
		Mode:        mode,
		MentionOnly: mention,
		Timeout:     time.Duration(timeoutSec) * time.Second,
	}

	// Short waits (<= 15s) return a standard buffered JSON response.
	if timeoutSec > 0 && timeoutSec <= 15 {
		res, err := a.store.WaitForMessagesWithOptions(r.Context(), p, opts)
		if err != nil {
			if r.Context().Err() != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "wait interrupted")
				return
			}
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	// Long/indefinite wait: commit 200 OK + leading space heartbeat immediately after ACL validation
	// so client ResponseHeaderTimeout & read-stall watchdog engage immediately without hanging.
	flusher, canFlush := w.(http.Flusher)
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := w.Write([]byte(" ")); err != nil {
		return
	}
	if canFlush {
		flusher.Flush()
	}

	waitCtx, cancelWait := context.WithCancel(r.Context())
	defer cancelWait()

	type waitOutcome struct {
		res WaitResult
		err error
	}
	doneCh := make(chan waitOutcome, 1)
	go func() {
		res, err := a.store.WaitForMessagesWithOptions(waitCtx, p, opts)
		doneCh <- waitOutcome{res: res, err: err}
	}()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case out := <-doneCh:
			if out.err != nil {
				if r.Context().Err() != nil {
					// Server shutting down or client disconnected — close without fake timed_out:true.
					return
				}
				_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
				_ = json.NewEncoder(w).Encode(map[string]string{"error": out.err.Error()})
				if canFlush {
					flusher.Flush()
				}
				return
			}
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			_ = json.NewEncoder(w).Encode(out.res)
			if canFlush {
				flusher.Flush()
			}
			return

		case <-ticker.C:
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := w.Write([]byte(" ")); err != nil {
				cancelWait()
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
	}
}

func (a *api) handleEvents(w http.ResponseWriter, r *http.Request, p *Principal) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	var rooms []string
	if raw := strings.TrimSpace(r.URL.Query().Get("rooms")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				if !strings.HasSuffix(part, "/*") && !strings.HasSuffix(part, "-*") {
					part = a.store.ResolveRoomAlias(part)
				}
				if !p.CanSubscribeRoomPattern(part) {
					writeJSONError(w, http.StatusForbidden, "forbidden room in events filter")
					return
				}
				rooms = append(rooms, part)
			}
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	writeSSE := func(format string, args ...any) error {
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	trackListening := r.URL.Query().Get("listen") == "1" || strings.EqualFold(r.URL.Query().Get("listen"), "true")
	sub := a.store.Subscribe(p, rooms, trackListening, true)
	defer sub.Cancel()

	if err := writeSSE(": connected\n\n"); err != nil {
		return
	}
	if initBytes, err := json.Marshal(Event{Type: "presence", Presence: a.store.Presence(p)}); err == nil {
		if err := writeSSE("event: presence\ndata: %s\n\n", initBytes); err != nil {
			return
		}
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.Reset:
			return
		case <-sub.Done:
			return
		case <-ticker.C:
			if err := writeSSE(": ping\n\n"); err != nil {
				return
			}
		case ev := <-sub.Events:
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if err := writeSSE("event: %s\ndata: %s\n\n", ev.Type, payload); err != nil {
				return
			}
		}
	}
}
