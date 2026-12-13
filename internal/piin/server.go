package piin

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed ui.html
var embeddedUI []byte

type ctxKeyPrincipal struct{}

func principalFromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKeyPrincipal{}).(*Principal)
	return p
}

// NewHTTPHandler builds the complete HTTP handler serving /mcp, /api/*, /healthz, and the embedded Web UI at /.
func NewHTTPHandler(store *Store, auth *Authenticator) http.Handler {
	mux := http.NewServeMux()

	// Stateless Streamable HTTP MCP handler bound per authenticated request.
	// DisableLocalhostProtection is safe here because /mcp strictly enforces Bearer authentication
	// before reaching this handler, and disabling Host-localhost checks ensures tailscale serve,
	// Caddy, and Cloudflare Tunnel work out of the box.
	mcpMaxBody := store.maxFileBytes*4/3 + 2*1024*1024
	if mcpMaxBody < 4*1024*1024 {
		mcpMaxBody = 4 * 1024 * 1024
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server {
			p := principalFromContext(r.Context())
			if p == nil {
				return nil
			}
			return NewMCPServer(store, p)
		},
		&mcp.StreamableHTTPOptions{
			Stateless:                  true,
			JSONResponse:               true,
			DisableLocalhostProtection: true,
			MaxRequestBodyBytes:        mcpMaxBody,
		},
	)

	requireAuth := func(next func(http.ResponseWriter, *http.Request, *Principal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			p, err := auth.AuthenticateRequest(r)
			if err != nil {
				w.Header().Set("WWW-Authenticate", `Bearer realm="piin"`)
				writeJSONError(w, http.StatusUnauthorized, err.Error())
				return
			}
			ctx := context.WithValue(r.Context(), ctxKeyPrincipal{}, p)
			next(w, r.WithContext(ctx), p)
		}
	}

	// Health check (unauthenticated, zero sensitive metadata).
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"name":    "piin",
			"version": ServerVersion,
		})
	})

	// Embedded zero-build human Web UI (exact root match avoids conflict with methodless /mcp).
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = w.Write(embeddedUI)
	})

	// MCP Streamable HTTP endpoint (authenticated).
	mux.Handle("/mcp", requireAuth(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		mcpHandler.ServeHTTP(w, r)
	}))

	// --- Symmetric REST + SSE API (/api/*) ---

	mux.HandleFunc("GET /api/me", requireAuth(func(w http.ResponseWriter, _ *http.Request, p *Principal) {
		store.Touch(p)
		writeJSON(w, http.StatusOK, p)
	}))

	mux.HandleFunc("GET /api/rooms", requireAuth(func(w http.ResponseWriter, _ *http.Request, p *Principal) {
		rooms, err := store.ListRooms(p)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		openQuestions, err := store.ListOpenQuestions(p)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"rooms":          rooms,
			"presence":       store.Presence(p),
			"open_questions": openQuestions,
		})
	}))

	mux.HandleFunc("POST /api/rooms", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		var req struct {
			Name     string `json:"name"`
			Topic    string `json:"topic"`
			Autonomy string `json:"autonomy"`
			Board    string `json:"board"`
		}
		if err := decodeJSONBody(r, &req, MaxBoardBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		detail, err := store.CreateOrUpdateRoom(p, strings.ToLower(strings.TrimSpace(req.Name)), req.Topic, req.Autonomy, req.Board)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
	}))

	mux.HandleFunc("PATCH /api/rooms/{room}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		var req struct {
			Topic    *string `json:"topic"`
			Autonomy *string `json:"autonomy"`
		}
		if err := decodeJSONBody(r, &req, 8192); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		detail, err := store.UpdateRoomSettings(p, room, req.Topic, req.Autonomy)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))

	mux.HandleFunc("GET /api/rooms/{room}/messages", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		var sincePtr *int64
		if raw := r.URL.Query().Get("since_id"); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid since_id")
				return
			}
			sincePtr = &v
		}
		limit := DefaultReadLim
		if raw := r.URL.Query().Get("limit"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid limit")
				return
			}
			limit = v
		}
		advance := r.URL.Query().Get("advance") != "false"
		res, err := store.ReadRoom(p, room, sincePtr, limit, advance)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/rooms/{room}/messages", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		var req struct {
			Body       string   `json:"body"`
			Kind       string   `json:"kind"`
			FileIDs    []string `json:"file_ids"`
			ResolvesID int64    `json:"resolves_id"`
		}
		if err := decodeJSONBody(r, &req, MaxMessageBytes+8192); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		msg, err := store.PostMessage(p, PostInput{
			Room:       room,
			Body:       req.Body,
			Kind:       req.Kind,
			FileIDs:    req.FileIDs,
			ResolvesID: req.ResolvesID,
		})
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, msg)
	}))

	mux.HandleFunc("PUT /api/rooms/{room}/board", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		var req struct {
			Content     string  `json:"content"`
			ExpectedRev int64   `json:"expected_rev"`
			Topic       *string `json:"topic"`
		}
		if err := decodeJSONBody(r, &req, MaxBoardBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := store.UpdateBoard(p, room, req.Content, req.ExpectedRev, req.Topic)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		if res.Conflict {
			writeJSON(w, http.StatusConflict, res)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/messages/{id}/resolve", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid message id")
			return
		}
		var req struct {
			Reopen bool `json:"reopen"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			_ = decodeJSONBody(r, &req, 4096)
		}
		msg, err := store.ResolveMessage(p, id, req.Reopen)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, msg)
	}))

	mux.HandleFunc("POST /api/rooms/{room}/files", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		ct := strings.ToLower(r.Header.Get("Content-Type"))

		var (
			filename string
			mimeType string
			data     []byte
		)

		if strings.HasPrefix(ct, "multipart/form-data") {
			maxForm := store.maxFileBytes + 2*1024*1024
			r.Body = http.MaxBytesReader(w, r.Body, maxForm)
			if err := r.ParseMultipartForm(4 * 1024 * 1024); err != nil {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "file upload too large or malformed multipart form")
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "missing multipart field 'file'")
				return
			}
			defer f.Close()
			limited := io.LimitReader(f, store.maxFileBytes+1)
			raw, err := io.ReadAll(limited)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "failed reading uploaded file")
				return
			}
			if int64(len(raw)) > store.maxFileBytes {
				writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("file exceeds %d bytes", store.maxFileBytes))
				return
			}
			filename = hdr.Filename
			mimeType = hdr.Header.Get("Content-Type")
			data = raw
		} else {
			var req struct {
				Filename      string `json:"filename"`
				Content       string `json:"content"`
				ContentBase64 string `json:"content_base64"`
				MIMEType      string `json:"mime_type"`
			}
			if err := decodeJSONBody(r, &req, store.maxFileBytes*4/3+1024*1024); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			filename = req.Filename
			mimeType = req.MIMEType
			if req.ContentBase64 != "" {
				var err error
				data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(req.ContentBase64))
				if err != nil {
					writeJSONError(w, http.StatusBadRequest, "invalid content_base64")
					return
				}
			} else {
				data = []byte(req.Content)
			}
		}

		meta, err := store.SaveAttachment(p, room, filename, mimeType, data)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, meta)
	}))

	mux.HandleFunc("GET /api/files/{id}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		meta, data, err := store.GetAttachment(p, r.PathValue("id"))
		if err != nil {
			handleStoreError(w, err)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		safeName := strings.ReplaceAll(meta.Filename, `"`, `_`)
		if meta.IsImage {
			w.Header().Set("Content-Type", meta.MIMEType)
			w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeName))
		} else {
			// Force download for SVG, HTML, scripts, binaries, and text to prevent stored XSS in origin.
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))

	mux.HandleFunc("GET /api/events", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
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
					if !p.CanAccessRoom(part) {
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
		w.Header().Set("X-Accel-Buffering", "no") // Disable nginx/proxy buffering for live SSE.

		ch, cancel := store.Subscribe(p, rooms, false)
		defer cancel()

		// Send immediate connected comment + initial presence snapshot.
		_, _ = fmt.Fprintf(w, ": connected\n\n")
		if initBytes, err := json.Marshal(Event{Type: "presence", Presence: store.Presence(p)}); err == nil {
			_, _ = fmt.Fprintf(w, "event: presence\ndata: %s\n\n", initBytes)
		}
		flusher.Flush()

		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = fmt.Fprintf(w, ": ping\n\n")
				flusher.Flush()
			case ev := <-ch:
				payload, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
				flusher.Flush()
			}
		}
	}))

	return mux
}

func decodeJSONBody(r *http.Request, dst any, maxBytes int64) error {
	defer r.Body.Close()
	limited := io.LimitReader(r.Body, maxBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return errors.New("failed to read request body")
	}
	if int64(len(raw)) > maxBytes {
		return ErrFileTooLarge
	}
	if len(raw) == 0 {
		return errors.New("empty JSON body")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func handleStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		writeJSONError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrFileTooLarge):
		writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrBoardConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}
