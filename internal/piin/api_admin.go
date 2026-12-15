package piin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (a *api) adminTokenViews() []AdminTokenView {
	activeRooms, _ := a.store.ActiveRoomNames()
	return a.auth.ListAdminTokens(activeRooms)
}

func (a *api) adminTokenViewByName(name string) *AdminTokenView {
	for _, v := range a.adminTokenViews() {
		if strings.EqualFold(v.Name, name) {
			cp := v
			return &cp
		}
	}
	return nil
}

func (a *api) handleListTokens(w http.ResponseWriter, _ *http.Request, _ *Principal) {
	writeJSON(w, http.StatusOK, map[string]any{
		"tokens": a.adminTokenViews(),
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
	_, updated, err := a.auth.GrantRoomAccess(req.Room, req.Mode, req.Principals)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	if updated > 0 {
		a.store.InvalidateSubscribers(req.Principals...)
		a.broadcastJoinRequests()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"updated": updated,
		"tokens":  a.adminTokenViews(),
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
	if req.Replace {
		a.store.InvalidateSubscribers(principal.Name)
	}
	a.broadcastJoinRequests()
	var out any = principal
	if v := a.adminTokenViewByName(principal.Name); v != nil {
		out = v
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"principal": out,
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
	a.broadcastJoinRequests()
	var out any = principal
	if v := a.adminTokenViewByName(principal.Name); v != nil {
		out = v
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"principal": out,
	})
}

func (a *api) handleRotateToken(w http.ResponseWriter, r *http.Request, actor *Principal) {
	name := r.PathValue("name")
	keepID := ""
	if name == actor.Name && actor.CredentialMethod == loginWeb {
		keepID = actor.CredentialID
	}
	principal, rawTok, revoked, err := a.auth.rotateToken(name, keepID)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	for _, id := range revoked {
		a.store.InvalidateCredential(principal.Name, id)
	}
	a.store.InvalidateCredential(principal.Name, "")
	a.broadcastJoinRequests()
	var out any = principal
	if v := a.adminTokenViewByName(principal.Name); v != nil {
		out = v
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"principal": out,
		"token":     rawTok,
	})
}

func (a *api) handleRevokeDevice(w http.ResponseWriter, r *http.Request, p *Principal) {
	name := r.PathValue("name")
	deviceID := r.PathValue("device_id")
	activeRooms, _ := a.store.ActiveRoomNames()
	view, err := a.auth.RevokeDeviceToken(name, deviceID, p.Name, p.CredentialID, activeRooms)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error(), "code": "member_not_found"})
		case errors.Is(err, ErrDeviceNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error(), "code": "device_not_found"})
		case errors.Is(err, ErrCannotRevokeCurrentDevice):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "code": "cannot_revoke_current_device"})
		case errors.Is(err, ErrLastCredential):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error(), "code": "last_credential"})
		default:
			handleStoreError(w, err)
		}
		return
	}
	a.store.InvalidateCredential(view.Name, strings.TrimSpace(deviceID))
	a.broadcastJoinRequests()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"revoked_device_id": strings.TrimSpace(deviceID),
		"principal":         view,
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
	a.broadcastJoinRequests()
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
