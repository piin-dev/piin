package piin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestWaitManualAckAcrossDisconnectAndRead(t *testing.T) {
	store, auth, tokens, server := setupTestEnv(t)
	writer, _ := auth.Authenticate(tokens["owner"])
	reader, _ := auth.Authenticate(tokens["codex"])
	const room = "atlas/main"
	post := func(body string) Message {
		t.Helper()
		msg, err := store.PostMessage(writer, PostInput{Room: room, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	post("context")
	client := &http.Client{Transport: &bearerTransport{token: tokens["codex"]}, Timeout: 3 * time.Second}
	waitURL := server.URL + "/api/wait?mode=mention&ack=manual&timeout="
	// Start a streaming wait before the mention, then lose its response.
	stream, err := client.Get(waitURL + "0")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	first := post("@codex when you return")
	var live WaitResult
	if err := json.NewDecoder(stream.Body).Decode(&live); err != nil || !slices.Equal(live.AckIDs, []int64{first.ID}) {
		t.Fatalf("live receipt: %+v, %v", live, err)
	}
	// No ACK. A reconnect must get the same notification, even outside focus.
	res, err := client.Get(waitURL + "2&scope=other/main")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var replay WaitResult
	if err := json.NewDecoder(res.Body).Decode(&replay); err != nil || len(replay.Messages) != 1 ||
		replay.Messages[0].ID != first.ID || !slices.Equal(replay.AckIDs, live.AckIDs) {
		t.Fatalf("reconnect: %+v, %v", replay, err)
	}
	second := post("@all later")
	for range 2 {
		body, _ := json.Marshal(map[string][]int64{"ack_ids": replay.AckIDs})
		ack, err := client.Post(server.URL+"/api/wait/ack", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		ack.Body.Close()
		if ack.StatusCode != http.StatusNoContent {
			t.Fatalf("ack status %d", ack.StatusCode)
		}
	}
	opts := WaitOptions{ManualAck: true, Timeout: 100 * time.Millisecond}
	next, err := store.WaitForMessagesWithOptions(t.Context(), reader, opts)
	if err != nil || len(next.Messages) != 1 || next.Messages[0].ID != second.ID {
		t.Fatalf("late confirmation skipped a newer message: %+v, %v", next, err)
	}
	// Explicit read from another device sharing this identity takes precedence.
	otherDevice := *reader
	otherDevice.CredentialID = "another-device"
	read, err := store.ReadRoom(&otherDevice, room, ReadOptions{AdvanceCursor: true})
	if err != nil || len(read.Messages) != 3 {
		t.Fatalf("missing unread history: %+v, %v", read, err)
	}
	quiet, err := store.WaitForMessagesWithOptions(t.Context(), reader, opts)
	if err != nil || !quiet.TimedOut || len(quiet.AckIDs) != 0 {
		t.Fatalf("read message replayed: %+v, %v", quiet, err)
	}
}

func TestWaitAckUsesCurrentRoomAccessAndExistingIDs(t *testing.T) {
	store, auth, tokens, _ := setupTestEnv(t)
	writer, _ := auth.Authenticate(tokens["owner"])
	reader, _ := auth.Authenticate(tokens["bot"])
	post := func(room string) int64 {
		t.Helper()
		m, err := store.PostMessage(writer, PostInput{Room: room, Body: "@bot"})
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	allowed := post("support/feedback")
	hidden := post("private/main")
	for _, ids := range [][]int64{nil, {allowed, 0}, make([]int64, maxWaitMessages+1)} {
		if err := store.ackWait(reader, ids); err == nil {
			t.Fatalf("accepted invalid receipt %v", ids)
		}
	}
	if err := store.ackWait(reader, []int64{allowed, hidden, hidden + 1000}); err != nil {
		t.Fatal(err)
	}
	newer := post("support/feedback")
	expanded := *reader
	expanded.Rooms = []string{"*"}
	res, err := store.WaitForMessagesWithOptions(t.Context(), &expanded, WaitOptions{ManualAck: true, Mode: WaitModeAll, Timeout: time.Second})
	if err != nil || !slices.Equal(res.AckIDs, []int64{hidden, newer}) {
		t.Fatalf("confirmation escaped accessible messages: %+v, %v", res, err)
	}
}
