package piin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
)

// HTTPHandlerOptions configures optional server capabilities.
type HTTPHandlerOptions struct {
	UpdateChecker  *UpdateChecker
	OnRestart      func()
	SelfUpdateFunc func(ctx context.Context) (*UpdateInfo, bool, error)
}

type api struct {
	store            *Store
	auth             *Authenticator
	opts             HTTPHandlerOptions
	uiSub            fs.FS
	indexBytes       []byte
	joinBroker       *joinBroker
	wakeTests        wakeTests
	updateInProgress atomic.Bool
}

// NewHTTPHandler builds the complete HTTP handler serving /api/*, /healthz, and the embedded Web UI at /.
func NewHTTPHandler(store *Store, auth *Authenticator) http.Handler {
	return NewHTTPHandlerWithOptions(store, auth, HTTPHandlerOptions{})
}

// NewHTTPHandlerWithOptions builds the HTTP handler with optional capabilities such as update notices and self-update.
func NewHTTPHandlerWithOptions(store *Store, auth *Authenticator, opts HTTPHandlerOptions) http.Handler {
	_, handler := newAPIHandler(store, auth, opts)
	return handler
}

func newAPIHandler(store *Store, auth *Authenticator, opts HTTPHandlerOptions) (*api, http.Handler) {
	uiSub, err := fs.Sub(embeddedUIFS, "ui")
	if err != nil {
		panic(err)
	}
	indexBytes, err := fs.ReadFile(uiSub, "index.html")
	if err != nil {
		panic(err)
	}
	a := &api{
		store:      store,
		auth:       auth,
		opts:       opts,
		uiSub:      uiSub,
		indexBytes: indexBytes,
	}
	a.joinBroker = newJoinBroker(a.broadcastJoinRequests)

	mux := http.NewServeMux()
	// Public health & embedded zero-build Web UI
	mux.HandleFunc("GET /healthz", a.handleHealth)
	mux.HandleFunc("GET /{$}", a.handleIndex)
	mux.HandleFunc("GET /assets/{file}", a.handleAsset)

	// Rooms, Overview & Presence (canonical two-segment <project>/<room> routes)
	mux.HandleFunc("GET /api/me", a.requireAuth(a.handleMe))
	mux.HandleFunc("POST /api/me/device", a.requireAuth(a.handleTokenLogin))
	mux.HandleFunc("DELETE /api/me/device", a.requireAuth(a.handleTokenLogout))
	mux.HandleFunc("GET /api/rooms", a.requireAuth(a.handleListRooms))
	mux.HandleFunc("POST /api/rooms", a.requireAuth(a.handleCreateRoom))
	mux.HandleFunc("PATCH /api/rooms/{project}/{room}", a.requireAuth(a.handleUpdateRoom))
	mux.HandleFunc("POST /api/rooms/{project}/{room}/close", a.requireAuth(a.handleCloseRoom))
	mux.HandleFunc("DELETE /api/rooms/{project}/{room}", a.requireAdmin(a.handleDeleteRoom))
	mux.HandleFunc("GET /api/overview", a.requireAuth(a.handleOverview))

	// Messages, Read Cursor, Whiteboard, Search & Attachments
	mux.HandleFunc("GET /api/rooms/{project}/{room}/messages", a.requireAuth(a.handleReadMessages))
	mux.HandleFunc("POST /api/rooms/{project}/{room}/messages", a.requireAuth(a.handlePostMessage))
	mux.HandleFunc("DELETE /api/rooms/{project}/{room}/messages", a.requireAdmin(a.handleClearRoomMessages))
	mux.HandleFunc("POST /api/rooms/{project}/{room}/read", a.requireAuth(a.handleMarkRead))
	mux.HandleFunc("PUT /api/rooms/{project}/{room}/board", a.requireAuth(a.handleUpdateBoard))
	mux.HandleFunc("PATCH /api/messages/{id}", a.requireAuth(a.handleEditMessage))
	mux.HandleFunc("DELETE /api/messages/{id}", a.requireAuth(a.handleDeleteMessage))
	mux.HandleFunc("POST /api/messages/{id}/resolve", a.requireAuth(a.handleResolveMessage))
	mux.HandleFunc("GET /api/search", a.requireAuth(a.handleSearch))
	mux.HandleFunc("POST /api/rooms/{project}/{room}/files", a.requireAuth(a.handleUploadFile))
	mux.HandleFunc("GET /api/files/{id}", a.requireAuth(a.handleDownloadFile))

	// Live wait (CLI/bots) & SSE stream (Web UI/bots)
	mux.HandleFunc("GET /api/wait", a.requireAuth(a.handleWait))
	mux.HandleFunc("POST /api/wake-test/ack", a.requireAuth(a.handleWakeAck))
	mux.HandleFunc("POST /api/admin/tokens/{name}/devices/{device_id}/wake-test", a.requireAdmin(a.handleWakeTest))
	mux.HandleFunc("GET /api/events", a.requireAuth(a.handleEvents))

	// Device-approval join requests (in-memory, zero DB migration, Cache-Control: no-store)
	mux.HandleFunc("POST /api/join-requests", a.handleCreateJoinRequest)
	mux.HandleFunc("GET /api/join-requests/{id}", a.handlePollJoinRequest)
	mux.HandleFunc("POST /api/join-requests/{id}/ack", a.handleAckJoinRequest)
	mux.HandleFunc("DELETE /api/join-requests/{id}", a.handleCancelJoinRequest)

	// Admin Tokens, Join Approvals & Self-Update
	mux.HandleFunc("GET /api/admin/join-requests", a.requireAdmin(a.handleAdminListJoinRequests))
	mux.HandleFunc("POST /api/admin/join-requests/{id}/approve", a.requireAdmin(a.handleAdminApproveJoinRequest))
	mux.HandleFunc("POST /api/admin/join-requests/{id}/deny", a.requireAdmin(a.handleAdminDenyJoinRequest))
	mux.HandleFunc("GET /api/admin/tokens", a.requireAdmin(a.handleListTokens))
	mux.HandleFunc("POST /api/admin/tokens/grant-room", a.requireAdmin(a.handleGrantRoom))
	mux.HandleFunc("POST /api/admin/tokens", a.requireAdmin(a.handleCreateToken))
	mux.HandleFunc("PATCH /api/admin/tokens/{name}", a.requireAdmin(a.handleUpdateToken))
	mux.HandleFunc("POST /api/admin/tokens/{name}/rotate", a.requireAdmin(a.handleRotateToken))
	mux.HandleFunc("DELETE /api/admin/tokens/{name}/devices/{device_id}", a.requireAdmin(a.handleRevokeDevice))
	mux.HandleFunc("DELETE /api/admin/tokens/{name}", a.requireAdmin(a.handleRevokeToken))
	mux.HandleFunc("POST /api/admin/update/check", a.requireAdmin(a.handleCheckUpdate))
	mux.HandleFunc("POST /api/admin/update", a.requireAdmin(a.handleSelfUpdate))

	return a, mux
}

// roomParam extracts the canonical two-segment "{project}/{room}" path parameter.
func (a *api) roomParam(r *http.Request) string {
	return strings.ToLower(strings.TrimSpace(r.PathValue("project")) + "/" + strings.TrimSpace(r.PathValue("room")))
}

func (a *api) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    "piin",
		"version": ServerVersion,
	})
}

func (a *api) requireAuth(next func(http.ResponseWriter, *http.Request, *Principal)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := a.auth.AuthenticateRequest(r)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="piin"`)
			writeJSONError(w, http.StatusUnauthorized, err.Error())
			return
		}
		w.Header().Set("X-Piin-Version", ServerVersion)
		next(w, r, p)
	}
}

func (a *api) requireAdmin(next func(http.ResponseWriter, *http.Request, *Principal)) http.HandlerFunc {
	return a.requireAuth(func(w http.ResponseWriter, r *http.Request, p *Principal) {
		if !p.HasPerm(PermAdmin) {
			writeJSONError(w, http.StatusForbidden, "admin permission required")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r, p)
	})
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
	case errors.Is(err, ErrGone):
		writeJSONError(w, http.StatusGone, err.Error())
	case errors.Is(err, ErrConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrFileTooLarge), errors.Is(err, ErrStorageFull):
		writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrInvalidInput):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("piin internal error: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
	}
}
