package piin

import (
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

func (a *api) handleReadMessages(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	q := r.URL.Query()
	opts := ReadOptions{
		Kind:                      q.Get("kind"),
		Limit:                     DefaultReadLim,
		AdvanceCursor:             q.Get("advance") != "false",
		IncludeFirstUnreadMention: q.Get("include") == "first_unread_mention",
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
	res, err := a.store.ReadRoom(p, room, opts)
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
		Members:    a.store.EnrichMembers(room, a.auth.ListRoomMembers(room)),
		CanPost:    res.Room.ArchivedAt == "" && p.HasRoomPerm(room, PermPost),
		CanBoard:   res.Room.ArchivedAt == "" && p.HasRoomPerm(room, PermBoard),
	})
}

func (a *api) handleMarkRead(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	var req struct {
		LastReadID int64 `json:"last_read_id"`
		BoardRev   int64 `json:"board_rev"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSONBody(r, &req, 4096); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	cursor, err := a.store.markRead(p, room, req.LastReadID, req.BoardRev)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"room":         room,
		"last_read_id": cursor,
	})
}

func (a *api) handlePostMessage(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	var req struct {
		Body        string   `json:"body"`
		Kind        string   `json:"kind"`
		FileIDs     []string `json:"file_ids"`
		ResolvesID  int64    `json:"resolves_id"`
		ClientMsgID string   `json:"client_msg_id"`
	}
	if err := decodeJSONBody(r, &req, MaxMessageBytes+8192); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg, err := a.store.postMessage(p, PostInput{
		Room:        room,
		Body:        req.Body,
		Kind:        req.Kind,
		FileIDs:     req.FileIDs,
		ResolvesID:  req.ResolvesID,
		ClientMsgID: req.ClientMsgID,
	}, a.auth.ListRoomMembers)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	if p.Role == RoleHuman {
		msg.DeliveryHint = a.computeDeliveryHint(room, msg)
	}
	writeJSON(w, http.StatusCreated, msg)
}

func (a *api) computeDeliveryHint(room string, msg Message) string {
	members := a.auth.ListRoomMembers(room)
	memberSet := make(map[string]struct{}, len(members))
	for _, m := range members {
		memberSet[strings.ToLower(m.Name)] = struct{}{}
	}
	if len(msg.Mentions) > 0 {
		var unknown []string
		for _, h := range msg.Mentions {
			lh := strings.ToLower(strings.TrimSpace(h))
			if lh == "" || lh == "all" {
				continue
			}
			if _, ok := memberSet[lh]; !ok {
				unknown = append(unknown, "@"+h)
			}
		}
		if len(unknown) > 0 {
			return fmt.Sprintf("unknown or non-member mention: %s (not woken)", strings.Join(unknown, ", "))
		}
		return ""
	}
	lead := a.store.RoomLeadAgent(room)
	if lead == "" {
		return fmt.Sprintf("no @mention and no default responder (lead_agent) set for #%s — saved as unread (use @handle, @all, or set lead_agent to wake)", room)
	}
	if !a.auth.PrincipalHasRoomPerm(lead, room, PermPost) {
		return fmt.Sprintf("lead_agent @%s cannot post in #%s — @mention an active agent directly", lead, room)
	}
	if !a.store.IsListeningInRoom(lead, room) {
		return fmt.Sprintf("lead_agent @%s is not currently listening in #%s — @mention an online agent to wake immediately", lead, room)
	}
	return ""
}

func (a *api) handleUpdateBoard(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	var req struct {
		Content     string `json:"content"`
		ExpectedRev int64  `json:"expected_rev"`
	}
	if err := decodeJSONBody(r, &req, MaxBoardBytes+4096); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.store.UpdateBoard(p, room, req.Content, req.ExpectedRev)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	if res.Conflict {
		writeJSON(w, http.StatusConflict, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) handleEditMessage(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	var req struct {
		Body *string `json:"body"`
		Kind *string `json:"kind"`
	}
	if err := decodeJSONBody(r, &req, MaxMessageBytes+4096); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	msg, err := a.store.editMessage(p, id, req.Body, req.Kind, a.auth.ListRoomMembers)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (a *api) handleDeleteMessage(w http.ResponseWriter, r *http.Request, p *Principal) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid message id")
		return
	}
	room, err := a.store.DeleteMessage(p, id)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"id":   id,
		"room": room,
	})
}

func (a *api) handleResolveMessage(w http.ResponseWriter, r *http.Request, p *Principal) {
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
	msg, err := a.store.ResolveMessage(p, id, req.Reopen)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (a *api) handleSearch(w http.ResponseWriter, r *http.Request, p *Principal) {
	q := r.URL.Query()
	limit := 20
	if raw := q.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = min(v, maxSearchLimit)
	}
	var beforeID int64
	if raw := q.Get("before_id"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeJSONError(w, http.StatusBadRequest, "invalid before_id")
			return
		}
		beforeID = v
	}
	msgs, err := a.store.searchMessages(r.Context(), p, q.Get("q"), q.Get("room"), q.Get("kind"), limit+1, beforeID)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":    strings.TrimSpace(q.Get("q")),
		"messages": msgs[:min(len(msgs), limit)],
		"has_more": len(msgs) > limit,
	})
}

func (a *api) handleUploadFile(w http.ResponseWriter, r *http.Request, p *Principal) {
	room := a.roomParam(r)
	ct := strings.ToLower(r.Header.Get("Content-Type"))

	var (
		filename string
		mimeType string
		data     []byte
	)

	if strings.HasPrefix(ct, "multipart/form-data") {
		maxForm := a.store.maxFileBytes + 2*1024*1024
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
		raw, err := io.ReadAll(io.LimitReader(f, a.store.maxFileBytes+1))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "failed reading uploaded file")
			return
		}
		if int64(len(raw)) > a.store.maxFileBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("file exceeds %d bytes", a.store.maxFileBytes))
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
		if err := decodeJSONBody(r, &req, a.store.maxFileBytes*4/3+1024*1024); err != nil {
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

	meta, err := a.store.SaveAttachment(p, room, filename, mimeType, data)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, meta)
}

func (a *api) handleDownloadFile(w http.ResponseWriter, r *http.Request, p *Principal) {
	meta, f, err := a.store.OpenAttachment(p, r.PathValue("id"))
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
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	if cd := mime.FormatMediaType(dispType, map[string]string{"filename": meta.Filename}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	} else {
		w.Header().Set("Content-Disposition", dispType)
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}
