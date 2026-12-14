package piin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (a *api) handleListTokens(w http.ResponseWriter, _ *http.Request, _ *Principal) {
	writeJSON(w, http.StatusOK, map[string]any{
		"tokens": a.auth.ListPrincipals(),
	})
}

func (a *api) handleGrantRoom(w http.ResponseWriter, r *http.Request, _ *Principal) {
	var req struct {
		Room       string   `json:"room"`
		Mode       string   `json:"mode"`
		Principals []string `json:"principals"`
	}
	if err := decodeJSONBody(r, &req, 32*1024); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	tokens, updated, err := a.auth.GrantRoomAccess(req.Room, req.Mode, req.Principals)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	if updated > 0 {
		a.store.InvalidateSubscribers(req.Principals...)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"updated": updated,
		"tokens":  tokens,
	})
}

func (a *api) handleCreateToken(w http.ResponseWriter, r *http.Request, _ *Principal) {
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
	principal, rawTok, err := a.auth.CreateToken(req.Name, req.Role, req.Rooms, req.Perms, req.Replace)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"principal": principal,
		"token":     rawTok,
	})
}

func (a *api) handleUpdateToken(w http.ResponseWriter, r *http.Request, _ *Principal) {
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
	principal, err := a.auth.UpdateToken(name, req.Role, req.Rooms, req.Perms)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	a.store.InvalidateSubscribers(principal.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"principal": principal,
	})
}

func (a *api) handleRotateToken(w http.ResponseWriter, r *http.Request, _ *Principal) {
	name := r.PathValue("name")
	principal, rawTok, err := a.auth.RotateToken(name)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	a.store.InvalidateSubscribers(principal.Name)
	writeJSON(w, http.StatusOK, map[string]any{
		"principal": principal,
		"token":     rawTok,
	})
}

func (a *api) handleRevokeToken(w http.ResponseWriter, r *http.Request, p *Principal) {
	name := r.PathValue("name")
	if err := a.auth.RevokeToken(name, p.Name); err != nil {
		handleStoreError(w, err)
		return
	}
	revoked := strings.ToLower(strings.TrimSpace(name))
	a.store.InvalidateSubscribers(revoked)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"revoked": revoked,
	})
}

func (a *api) handleCheckUpdate(w http.ResponseWriter, r *http.Request, _ *Principal) {
	checker := a.opts.UpdateChecker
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
}

func (a *api) handleSelfUpdate(w http.ResponseWriter, r *http.Request, _ *Principal) {
	if !a.updateInProgress.CompareAndSwap(false, true) {
		writeJSONError(w, http.StatusConflict, "update already in progress")
		return
	}
	defer a.updateInProgress.Store(false)

	if a.opts.SelfUpdateFunc == nil {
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
	if a.opts.SelfUpdateFunc != nil {
		info, updated, err = a.opts.SelfUpdateFunc(uCtx)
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

	if a.opts.UpdateChecker != nil {
		a.opts.UpdateChecker.ClearAvailable()
	}
	restarting := a.opts.OnRestart != nil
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
		time.AfterFunc(250*time.Millisecond, a.opts.OnRestart)
	}
}

func (a *api) handleMigrateV07(w http.ResponseWriter, r *http.Request, _ *Principal) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	if err := decodeJSONBody(r, &req, 4096); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}

	a.auth.writeMu.Lock()
	defer a.auth.writeMu.Unlock()

	rep, err := a.store.MigrateV07(a.auth.filePath, dryRun)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  err.Error(),
				"report": rep,
			})
			return
		}
		handleStoreError(w, err)
		return
	}
	if !dryRun && !rep.AlreadyV07 {
		if a.auth.filePath != "" {
			_ = a.auth.reloadIfNeeded(true)
		}
		a.store.publish(Event{Type: "room"})
		a.store.InvalidateSubscribers()
	}
	writeJSON(w, http.StatusOK, rep)
}
