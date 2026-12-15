package piin

import (
	"errors"
	"net/http"
	"strings"
)

// A direct API call never enrolls a device. Only explicit browser and CLI
// sign-ins with a manual token may create a new credential for themselves.
func (a *api) handleTokenLogin(w http.ResponseWriter, r *http.Request, p *Principal) {
	w.Header().Set("Cache-Control", "no-store")
	if p.CredentialMethod != loginManual {
		writeJSONError(w, http.StatusForbidden, "sign in with a manual token")
		return
	}
	var req struct {
		Client string `json:"client"`
		Label  string `json:"label"`
	}
	if err := decodeJSONBody(r, &req, 1024); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var method string
	switch req.Client {
	case "web":
		method = loginWeb
	case "cli":
		method = loginCLI
	default:
		writeJSONError(w, http.StatusBadRequest, "expected client web or cli")
		return
	}
	// requireAuth has validated this header. Check the same token again
	// in the writer transaction in case a rotation just took place.
	digest := HashToken(strings.TrimSpace(r.Header.Get("Authorization")[len("Bearer "):]))
	_, device, token, err := a.auth.issueDevice(p.Name, req.Label, method, digest, nil)
	if err != nil {
		switch {
		case errors.Is(err, ErrDeviceLimit):
			writeJSON(w, http.StatusConflict, map[string]string{"code": "device_limit_reached", "error": "remove an unused device before signing in"})
		case errors.Is(err, ErrMemberChanged), errors.Is(err, ErrNotFound):
			writeJSONError(w, http.StatusUnauthorized, "manual token has changed")
		default:
			handleStoreError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "device": device})
}

func (a *api) handleTokenLogout(w http.ResponseWriter, _ *http.Request, p *Principal) {
	w.Header().Set("Cache-Control", "no-store")
	if !tokenLogin(p.CredentialMethod) || p.CredentialID == "" {
		writeJSONError(w, http.StatusForbidden, "only token sign-in sessions can sign themselves out")
		return
	}
	if _, err := a.auth.RevokeDeviceToken(p.Name, p.CredentialID, "", "", nil); err != nil {
		handleStoreError(w, err)
		return
	}
	a.store.InvalidateCredential(p.Name, p.CredentialID)
	w.WriteHeader(http.StatusNoContent)
}
