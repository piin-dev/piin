package piin

import (
	"net/http"
	"strings"
)

func (a *api) handleMe(w http.ResponseWriter, _ *http.Request, p *Principal) {
	a.store.Touch(p)
	resp := struct {
		*Principal
		ServerVersion string      `json:"server_version,omitempty"`
		DeviceID      string      `json:"device_id,omitempty"`
		LoginMethod   string      `json:"login_method"`
		Update        *UpdateInfo `json:"update,omitempty"`
	}{Principal: p, ServerVersion: ServerVersion, DeviceID: p.CredentialID, LoginMethod: p.CredentialMethod}
	w.Header().Set("Cache-Control", "no-store")
	if p.HasPerm(PermAdmin) && a.opts.UpdateChecker != nil {
		resp.Update = a.opts.UpdateChecker.Available()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *api) handleListRooms(w http.ResponseWriter, r *http.Request, p *Principal) {
	incArchRaw := r.URL.Query().Get("include_archived")
	includeArchived := incArchRaw == "1" || strings.EqualFold(incArchRaw, "true")
	rooms, err := a.store.ListRoomsWithOptions(p, includeArchived)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	if scope := strings.TrimSpace(r.URL.Query().Get("scope")); scope != "" {
		patterns, err := a.store.ResolveWaitPatterns(p, nil, scope)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		if len(patterns) > 0 {
			filtered := make([]RoomSummary, 0, len(rooms))
			for _, rm := range rooms {
				if RoomMatchesPatterns(patterns, rm.Name) {
					filtered = append(filtered, rm)
				}
			}
			rooms = filtered
		}
	}
	resp := map[string]any{
		"server_version": ServerVersion,
		"me_role":        p.Role,
		"my_perms":       p.Perms,
		"my_rooms":       p.Rooms,
		"rooms":          rooms,
	}
	if inc := strings.TrimSpace(r.URL.Query().Get("include")); inc != "" {
		for _, part := range strings.Split(inc, ",") {
			switch strings.ToLower(strings.TrimSpace(part)) {
			case "open_questions":
				openQ, err := a.store.ListOpenQuestions(p)
				if err != nil {
					handleStoreError(w, err)
					return
				}
				resp["open_questions"] = openQ
			case "presence":
				resp["presence"] = a.store.Presence(p)
			}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *api) handleOverview(w http.ResponseWriter, _ *http.Request, p *Principal) {
	ov, err := a.store.GetOverview(p)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	roomNames := make([]string, 0, len(ov.Rooms))
	for _, r := range ov.Rooms {
		roomNames = append(roomNames, r.Name)
	}
	ov.Members = a.store.EnrichMembers("", a.auth.ListVisiblePrincipals(p, roomNames))
	writeJSON(w, http.StatusOK, ov)
}

func (a *api) handleCreateRoom(w http.ResponseWriter, r *http.Request, p *Principal) {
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
	detail, created, err := a.store.CreateRoom(p, RoomUpsertInput{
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
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, detail)
}

func (a *api) handleUpdateRoom(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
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
	detail, err := a.store.UpdateRoomSettings(p, room, req.Topic, req.Autonomy, req.LeadAgent, req.Project)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (a *api) handleCloseRoom(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	var req struct {
		Summary string `json:"summary"`
		ToRoom  string `json:"to_room"`
		Reopen  bool   `json:"reopen"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req, MaxMessageBytes+4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Reopen {
		detail, err := a.store.ReopenRoom(p, room)
		if err != nil {
			handleStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, CloseRoomResult{Room: detail})
		return
	}
	res, err := a.store.closeRoom(p, room, req.Summary, req.ToRoom, a.auth.ListRoomMembers)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) handleDeleteRoom(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	if err := a.store.DeleteRoom(p, room); err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": room,
	})
}

func (a *api) handleClearRoomMessages(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	deleted, err := a.store.ClearRoomMessages(p, room)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"room":    room,
		"deleted": deleted,
	})
}
