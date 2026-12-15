package piin

import (
	"net/http"
	"sync"
	"time"
)

// Only an active, opted-in wait can receive a test. Never put it on the room
// timeline or advance either cursor. Each receipt belongs to one credential.
type wakeDevice struct{ name, id string }
type wakeCheck struct {
	id      string
	receipt chan string
}
type wakeTests struct {
	listeners sync.Map // wakeDevice -> chan string
	checks    sync.Map // wakeDevice -> *wakeCheck
}

func (a *api) handleWakeTest(w http.ResponseWriter, r *http.Request, _ *Principal) {
	key := wakeDevice{r.PathValue("name"), r.PathValue("device_id")}
	listener, online := a.wakeTests.listeners.Load(key)
	report := func(status string) { writeJSON(w, http.StatusOK, map[string]string{"status": status}) }
	if !online {
		report("offline")
		return
	}
	id, err := randomHex(16)
	if err != nil {
		handleStoreError(w, err)
		return
	}
	check := &wakeCheck{id: id, receipt: make(chan string, 1)}
	if _, busy := a.wakeTests.checks.LoadOrStore(key, check); busy {
		report("busy")
		return
	}
	defer a.wakeTests.checks.CompareAndDelete(key, check)
	// A normal mention or a timeout may win the race with dispatch. A test
	// that was not delivered must never be reported as queued.
	select {
	case listener.(chan string) <- id:
	case <-time.After(time.Second):
		report("busy")
		return
	case <-r.Context().Done():
		return
	}
	select {
	case status := <-check.receipt:
		report(status)
	case <-time.After(15 * time.Second):
		report("unconfirmed")
	case <-r.Context().Done():
	}
}

func (a *api) handleWakeAck(w http.ResponseWriter, r *http.Request, p *Principal) {
	var req struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := decodeJSONBody(r, &req, 1024); err != nil || (req.Status != "queued" && req.Status != "failed" && req.Status != "resume_unconfirmed") {
		writeJSONError(w, http.StatusBadRequest, "invalid wake receipt")
		return
	}
	key := wakeDevice{p.Name, p.CredentialID}
	v, ok := a.wakeTests.checks.Load(key)
	if !ok || v.(*wakeCheck).id != req.ID {
		writeJSONError(w, http.StatusNotFound, "no matching wake test")
		return
	}
	select {
	case v.(*wakeCheck).receipt <- req.Status:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}
