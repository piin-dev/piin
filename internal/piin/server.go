package piin

import (
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed ui/*
var embeddedUIFS embed.FS

// Strict CSP: zero inline scripts permitted (all JS loads via /assets/*.js ES modules).
const uiCSPHeader = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

type ctxKeyPrincipal struct{}

func principalFromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKeyPrincipal{}).(*Principal)
	return p
}

// HTTPHandlerOptions configures optional server capabilities.
type HTTPHandlerOptions struct {
	UpdateChecker  *UpdateChecker
	OnRestart      func()
	SelfUpdateFunc func(ctx context.Context) (*UpdateInfo, bool, error)
}

// NewHTTPHandler builds the complete HTTP handler serving /mcp, /api/*, /healthz, and the embedded Web UI at /.
func NewHTTPHandler(store *Store, auth *Authenticator) http.Handler {
	return NewHTTPHandlerWithOptions(store, auth, HTTPHandlerOptions{})
}

// NewHTTPHandlerWithOptions builds the HTTP handler with optional capabilities such as passive update notices.
func NewHTTPHandlerWithOptions(store *Store, auth *Authenticator, opts HTTPHandlerOptions) http.Handler {
	mux := http.NewServeMux()

	// Stateless Streamable HTTP MCP handler bound per authenticated request.
	// DisableLocalhostProtection is safe because /mcp enforces Bearer auth before reaching this handler,
	// and disabling Host-localhost rejection allows tailscale serve, Caddy, and cloudflared proxies.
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
			w.Header().Set("X-Piin-Version", ServerVersion)
			ctx := context.WithValue(r.Context(), ctxKeyPrincipal{}, p)
			next(w, r.WithContext(ctx), p)
		}
	}

	requireAdmin := func(next func(http.ResponseWriter, *http.Request, *Principal)) http.HandlerFunc {
		return requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
			if !p.HasPerm(PermAdmin) {
				writeJSONError(w, http.StatusForbidden, "admin permission required")
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			next(w, r, p)
		})
	}

	// Health check (unauthenticated, zero sensitive metadata).
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"name":    "piin",
			"version": ServerVersion,
		})
	})

	// Embedded zero-build modular human Web UI (index.html + /assets/* ES modules & CSS).
	uiSub, err := fs.Sub(embeddedUIFS, "ui")
	if err != nil {
		panic(err)
	}
	indexBytes, err := fs.ReadFile(uiSub, "index.html")
	if err != nil {
		panic(err)
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", uiCSPHeader)
		_, _ = w.Write(indexBytes)
	})
	mux.HandleFunc("GET /assets/{file}", func(w http.ResponseWriter, r *http.Request) {
		name := path.Base(r.PathValue("file"))
		if name == "index.html" || strings.HasPrefix(name, ".") {
			http.NotFound(w, r)
			return
		}
		data, err := fs.ReadFile(uiSub, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		switch path.Ext(name) {
		case ".js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case ".css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	})

	// MCP Streamable HTTP endpoint (authenticated).
	mux.Handle("/mcp", requireAuth(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		mcpHandler.ServeHTTP(w, r)
	}))

	// --- Symmetric REST + SSE API (/api/*) ---

	mux.HandleFunc("GET /api/me", requireAuth(func(w http.ResponseWriter, _ *http.Request, p *Principal) {
		store.Touch(p)
		resp := struct {
			*Principal
			ServerVersion string      `json:"server_version,omitempty"`
			Update        *UpdateInfo `json:"update,omitempty"`
		}{Principal: p, ServerVersion: ServerVersion}
		if p.HasPerm(PermAdmin) && opts.UpdateChecker != nil {
			resp.Update = opts.UpdateChecker.Available()
		}
		writeJSON(w, http.StatusOK, resp)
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
			"server_version": ServerVersion,
			"my_rooms":       p.Rooms,
			"rooms":          rooms,
			"presence":       store.Presence(p),
			"open_questions": openQuestions,
		})
	}))

	mux.HandleFunc("GET /api/overview", requireAuth(func(w http.ResponseWriter, _ *http.Request, p *Principal) {
		ov, err := store.GetOverview(p)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ov)
	}))

	mux.HandleFunc("GET /api/search", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		q := r.URL.Query()
		limit := 20
		if raw := q.Get("limit"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid limit")
				return
			}
			limit = v
		}
		msgs, err := store.SearchMessages(p, q.Get("q"), q.Get("room"), q.Get("kind"), limit)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"query":    strings.TrimSpace(q.Get("q")),
			"messages": msgs,
		})
	}))

	mux.HandleFunc("GET /api/wait", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		q := r.URL.Query()
		var rooms []string
		if raw := strings.TrimSpace(q.Get("rooms")); raw != "" {
			for _, part := range strings.Split(raw, ",") {
				if part = strings.TrimSpace(part); part != "" {
					rooms = append(rooms, part)
				}
			}
		}
		timeoutSec := 25
		if raw := strings.TrimSpace(q.Get("timeout")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid timeout")
				return
			}
			timeoutSec = v
		}
		res, err := store.WaitForMessages(r.Context(), p, rooms, time.Duration(timeoutSec)*time.Second)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /api/rooms", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		var req struct {
			Name      string  `json:"name"`
			Project   *string `json:"project"`
			Topic     *string `json:"topic"`
			Autonomy  *string `json:"autonomy"`
			LeadAgent *string `json:"lead_agent"`
			Board     *string `json:"board"`
		}
		if err := decodeJSONBody(r, &req, MaxBoardBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		detail, err := store.CreateOrUpdateRoom(p, RoomUpsertInput{
			Name:      req.Name,
			Project:   req.Project,
			Topic:     req.Topic,
			Autonomy:  req.Autonomy,
			LeadAgent: req.LeadAgent,
			Board:     req.Board,
		})
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, detail)
	}))

	mux.HandleFunc("PATCH /api/rooms/{room}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		var req struct {
			Project   *string `json:"project"`
			Topic     *string `json:"topic"`
			Autonomy  *string `json:"autonomy"`
			LeadAgent *string `json:"lead_agent"`
		}
		if err := decodeJSONBody(r, &req, 8192); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		detail, err := store.UpdateRoomSettings(p, room, req.Topic, req.Autonomy, req.LeadAgent, req.Project)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))

	mux.HandleFunc("DELETE /api/rooms/{room}", requireAdmin(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		if err := store.DeleteRoom(p, room); err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"deleted": room,
		})
	}))

	mux.HandleFunc("GET /api/rooms/{room}/messages", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		q := r.URL.Query()
		opts := ReadOptions{
			Limit:         DefaultReadLim,
			AdvanceCursor: q.Get("advance") != "false",
		}
		if q.Get("latest") == "1" || q.Get("latest") == "true" {
			opts.Latest = true
		}
		if raw := q.Get("before_id"); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid before_id")
				return
			}
			opts.BeforeID = &v
		}
		if raw := q.Get("since_id"); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || v < 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid since_id")
				return
			}
			opts.SinceID = &v
		}
		if raw := q.Get("limit"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 {
				writeJSONError(w, http.StatusBadRequest, "invalid limit")
				return
			}
			opts.Limit = v
		}
		res, err := store.ReadRoom(p, room, opts)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			ReadResult
			Members  []RoomMember `json:"members"`
			CanPost  bool         `json:"can_post"`
			CanBoard bool         `json:"can_board"`
		}{
			ReadResult: res,
			Members:    auth.ListRoomMembers(room),
			CanPost:    p.HasRoomPerm(room, PermPost),
			CanBoard:   p.HasRoomPerm(room, PermBoard),
		})
	}))

	// --- Admin Token Management API (/api/admin/tokens*, requires admin permission) ---

	mux.HandleFunc("GET /api/admin/tokens", requireAdmin(func(w http.ResponseWriter, _ *http.Request, _ *Principal) {
		writeJSON(w, http.StatusOK, map[string]any{
			"tokens": auth.ListPrincipals(),
		})
	}))

	mux.HandleFunc("POST /api/admin/tokens/grant-room", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		var req struct {
			Room       string   `json:"room"`
			Mode       string   `json:"mode"`
			Principals []string `json:"principals"`
		}
		if err := decodeJSONBody(r, &req, 32*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		tokens, updated, err := auth.GrantRoomAccess(req.Room, req.Mode, req.Principals)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"updated": updated,
			"tokens":  tokens,
		})
	}))

	mux.HandleFunc("POST /api/admin/tokens", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		var req struct {
			Name    string   `json:"name"`
			Role    string   `json:"role"`
			Rooms   []string `json:"rooms"`
			Perms   []string `json:"perms"`
			Replace bool     `json:"replace"`
		}
		if err := decodeJSONBody(r, &req, 16*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		principal, rawTok, err := auth.CreateToken(req.Name, req.Role, req.Rooms, req.Perms, req.Replace)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "already exists") {
				status = http.StatusConflict
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"principal": principal,
			"token":     rawTok,
		})
	}))

	mux.HandleFunc("PATCH /api/admin/tokens/{name}", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		name := r.PathValue("name")
		var req struct {
			Role  *string  `json:"role"`
			Rooms []string `json:"rooms"`
			Perms []string `json:"perms"`
		}
		if err := decodeJSONBody(r, &req, 16*1024); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		principal, err := auth.UpdateToken(name, req.Role, req.Rooms, req.Perms)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"principal": principal,
		})
	}))

	mux.HandleFunc("POST /api/admin/tokens/{name}/rotate", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		name := r.PathValue("name")
		principal, rawTok, err := auth.RotateToken(name)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"principal": principal,
			"token":     rawTok,
		})
	}))

	mux.HandleFunc("DELETE /api/admin/tokens/{name}", requireAdmin(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		name := r.PathValue("name")
		if err := auth.RevokeToken(name, p.Name); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "not found") {
				status = http.StatusNotFound
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"revoked": strings.ToLower(strings.TrimSpace(name)),
		})
	}))

	// --- Admin Self-Update API (/api/admin/update*, requires admin permission) ---
	var updateInProgress atomic.Bool

	mux.HandleFunc("POST /api/admin/update/check", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		checker := opts.UpdateChecker
		if checker == nil {
			checker = NewUpdateChecker(ServerVersion)
		}
		cctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		info, err := checker.CheckNow(cctx)
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, "check update failed: "+err.Error())
			return
		}
		can, mode, hint := SelfUpdateCapability()
		writeJSON(w, http.StatusOK, map[string]any{
			"current":         ServerVersion,
			"up_to_date":      info == nil,
			"update":          info,
			"can_self_update": can,
			"mode":            mode,
			"command_hint":    hint,
		})
	}))

	mux.HandleFunc("POST /api/admin/update", requireAdmin(func(w http.ResponseWriter, r *http.Request, _ *Principal) {
		if !updateInProgress.CompareAndSwap(false, true) {
			writeJSONError(w, http.StatusConflict, "update already in progress")
			return
		}
		defer updateInProgress.Store(false)

		if opts.SelfUpdateFunc == nil {
			if can, mode, hint := SelfUpdateCapability(); !can {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":        "in-place self-update unavailable in current deployment mode (" + mode + ")",
					"mode":         mode,
					"command_hint": hint,
				})
				return
			}
		}

		uCtx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()

		var (
			info    *UpdateInfo
			updated bool
			err     error
		)
		if opts.SelfUpdateFunc != nil {
			info, updated, err = opts.SelfUpdateFunc(uCtx)
		} else {
			info, updated, err = SelfUpdate(uCtx, SelfUpdateOptions{CurrentVersion: ServerVersion})
		}
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		if !updated {
			cur, lat := ServerVersion, ServerVersion
			if info != nil {
				cur, lat = info.Current, info.Latest
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"updated":    false,
				"current":    cur,
				"latest":     lat,
				"restarting": false,
			})
			return
		}

		if opts.UpdateChecker != nil {
			opts.UpdateChecker.ClearAvailable()
		}
		restarting := opts.OnRestart != nil
		cur, lat := ServerVersion, ""
		if info != nil {
			cur, lat = info.Current, info.Latest
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"updated":    true,
			"current":    cur,
			"latest":     lat,
			"restarting": restarting,
		})
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if restarting {
			time.AfterFunc(250*time.Millisecond, opts.OnRestart)
		}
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
			Project     *string `json:"project"`
		}
		if err := decodeJSONBody(r, &req, MaxBoardBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := store.UpdateBoard(p, room, req.Content, req.ExpectedRev, req.Topic, req.Project)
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

	mux.HandleFunc("DELETE /api/rooms/{room}/messages", requireAdmin(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		room := r.PathValue("room")
		q := r.URL.Query().Get("keep_decisions")
		keepDecisions := q == "1" || strings.EqualFold(q, "true")
		deleted, err := store.ClearRoomMessages(p, room, keepDecisions)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":             true,
			"room":           room,
			"deleted":        deleted,
			"keep_decisions": keepDecisions,
		})
	}))

	mux.HandleFunc("PATCH /api/messages/{id}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid message id")
			return
		}
		var req struct {
			Body string  `json:"body"`
			Kind *string `json:"kind"`
		}
		if err := decodeJSONBody(r, &req, MaxMessageBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		msg, err := store.EditMessage(p, id, req.Body, req.Kind)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, msg)
	}))

	mux.HandleFunc("DELETE /api/messages/{id}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid message id")
			return
		}
		room, err := store.DeleteMessage(p, id)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"id":   id,
			"room": room,
		})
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

	// Stream attachment directly from disk (no full-file RAM buffering) with RFC 2231 Content-Disposition & XSS headers.
	mux.HandleFunc("GET /api/files/{id}", requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		meta, f, err := store.OpenAttachment(p, r.PathValue("id"))
		if err != nil {
			handleStoreError(w, err)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil {
			handleStoreError(w, err)
			return
		}

		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		dispType := "attachment"
		if meta.IsImage {
			w.Header().Set("Content-Type", meta.MIMEType)
			dispType = "inline"
		} else {
			// Force download for SVG, HTML, scripts, binaries, and text to prevent stored XSS in origin.
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		if cd := mime.FormatMediaType(dispType, map[string]string{"filename": meta.Filename}); cd != "" {
			w.Header().Set("Content-Disposition", cd)
		} else {
			w.Header().Set("Content-Disposition", dispType)
		}
		http.ServeContent(w, r, "", info.ModTime(), f)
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
		sub := store.Subscribe(p, rooms, trackListening, true)
		defer sub.Cancel()

		if err := writeSSE(": connected\n\n"); err != nil {
			return
		}
		if initBytes, err := json.Marshal(Event{Type: "presence", Presence: store.Presence(p)}); err == nil {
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
			case <-sub.Done:
				// Slow consumer overflow: close stream cleanly so the client reconnects and catches up.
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
	case errors.Is(err, ErrFileTooLarge), errors.Is(err, ErrStorageFull):
		writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrBoardConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("piin internal error: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
	}
}
