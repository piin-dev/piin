package piin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostRetryResolvesAndPublishesOnce(t *testing.T) {
	store, auth, tokens, srv := setupTestEnv(t)
	owner, _ := auth.Authenticate(tokens["owner"])
	agent, _ := auth.Authenticate(tokens["codex"])
	const room = "team/main"
	ask, err := store.PostMessage(agent, PostInput{Room: room, Body: "Ready?", Kind: KindAskHuman})
	if err != nil {
		t.Fatal(err)
	}
	sub := store.Subscribe(agent, []string{room}, false, false)
	defer sub.Cancel()
	client := &http.Client{Transport: &bearerTransport{token: tokens["owner"]}}
	post := func(payload string, want int) Message {
		t.Helper()
		resp, err := client.Post(srv.URL+"/api/rooms/"+room+"/messages", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("POST status = %d, want %d", resp.StatusCode, want)
		}
		var msg Message
		if want == http.StatusCreated {
			if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
				t.Fatal(err)
			}
		}
		return msg
	}
	payload := fmt.Sprintf(`{"client_msg_id":"r_1","body":" Yes ","resolves_id":%d}`, ask.ID)
	first := post(payload, 201)
	if first.ID <= ask.ID || first.ClientMsgID != "r_1" {
		t.Fatalf("receipt: %+v", first)
	}
	for range 3 {
		if got := post(payload, 201); got.ID != first.ID {
			t.Fatalf("retry: %+v", got)
		}
	}
	post(`{"client_msg_id":"r_1","body":"Yes"}`, 409)
	post(`{"client_msg_id":"empty","file_ids":[" ",""]}`, 400)
	post(`{"client_msg_id":"bad key","body":"Yes"}`, 400)
	post(fmt.Sprintf(`{"client_msg_id":"%s","body":"Yes"}`, strings.Repeat("x", 65)), 400)
	for _, want := range []string{"message", "resolved"} {
		select {
		case ev := <-sub.Events:
			if ev.Type != want || (want == "message" && ev.Message.ClientMsgID != first.ClientMsgID) {
				t.Fatalf("event: %+v", ev)
			}
		default:
			t.Fatalf("missing %s", want)
		}
	}
	select {
	case ev := <-sub.Events:
		t.Fatalf("duplicate event: %+v", ev)
	default:
	}
	edited := "Ready to go"
	if _, err := store.EditMessage(owner, first.ID, &edited, nil); err != nil {
		t.Fatal(err)
	}
	if got := post(payload, 201); got.Body != edited || got.ID != first.ID {
		t.Fatalf("retry reverted edit: %+v", got)
	}
	writer := *owner
	writer.Perms = []string{PermPost}
	ack, err := store.PostMessage(&writer, PostInput{Room: room, Body: "Yes", ResolvesID: ask.ID, ClientMsgID: "r_1"})
	if err != nil || ack.ID != first.ID || ack.Body != "" || len(ack.Attachments) != 0 {
		t.Fatalf("post-only replay: %+v, %v", ack, err)
	}
	result, err := store.ReadRoom(owner, room, ReadOptions{Latest: true})
	if err != nil || len(result.Messages) != 2 || result.Messages[0].ResolvedAt == "" || result.Messages[1].ClientMsgID != "r_1" {
		t.Fatalf("read: %+v, %v", result, err)
	}
}

func TestPostRetryScopeAndRestart(t *testing.T) {
	opts := StoreOptions{DBPath: filepath.Join(t.TempDir(), "piin.db")}
	store, err := OpenStore(opts)
	if err != nil {
		t.Fatal(err)
	}
	author := &Principal{Name: "writer", Role: RoleAgent, Rooms: []string{"*"}, Perms: []string{PermPost, PermRead}}
	input := PostInput{Room: "team/main", Body: "hello", ClientMsgID: "one-send"}
	type result struct {
		msg Message
		err error
	}
	responses := make(chan result, 8)
	for range cap(responses) {
		go func() { m, err := store.PostMessage(author, input); responses <- result{m, err} }()
	}
	var first int64
	for range cap(responses) {
		r := <-responses
		if r.err != nil || r.msg.ID == 0 || (first != 0 && r.msg.ID != first) {
			t.Fatalf("concurrent retry: %+v", r)
		}
		first = r.msg.ID
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = OpenStore(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	input.Kind = KindChat
	input.Body = "  hello\n"
	if m, err := store.PostMessage(author, input); err != nil || m.ID != first {
		t.Fatalf("restart retry: %+v %v", m, err)
	}
	for _, change := range []PostInput{{Body: "changed"}, {Body: "hello", Kind: KindAskHuman}, {Body: "hello", FileIDs: []string{"different"}}} {
		change.Room, change.ClientMsgID = input.Room, input.ClientMsgID
		if _, err := store.PostMessage(author, change); !errors.Is(err, ErrConflict) {
			t.Fatalf("changed payload: %v", err)
		}
	}
	other := *author
	other.Rooms = []string{"team/main:read"}
	if _, err := store.PostMessage(&other, input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("replay bypassed ACL: %v", err)
	}
	other.Rooms, other.Name = author.Rooms, "second"
	if m, err := store.PostMessage(&other, input); err != nil || m.ID == first {
		t.Fatalf("different author: %+v %v", m, err)
	}
	secondRoom := input
	secondRoom.Room = "team/other"
	if m, err := store.PostMessage(author, secondRoom); err != nil || m.ID == first {
		t.Fatalf("different room: %+v %v", m, err)
	}
	// Unkeyed clients can deliberately repeat identical text.
	input.ClientMsgID = ""
	a, err := store.PostMessage(author, input)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := store.PostMessage(author, input); err != nil || b.ID == a.ID {
		t.Fatalf("unkeyed repeat: %+v %v", b, err)
	}
}
