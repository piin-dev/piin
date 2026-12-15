package piin

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"testing"
)

func TestMultipartImagePreviewAndLegacyRead(t *testing.T) {
	store, auth, tokens, srv := setupTestEnv(t)
	owner, ok := auth.Authenticate(tokens["owner"])
	if !ok {
		t.Fatal("invalid test fixture")
	}
	upload := func(name string, data []byte) AttachmentMeta {
		t.Helper()
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		part, err := w.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(data); err != nil {
			t.Fatal(err)
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/boa/main/files", &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", w.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+tokens["owner"])
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("upload %d", res.StatusCode)
		}
		var meta AttachmentMeta
		if err = json.NewDecoder(res.Body).Decode(&meta); err != nil {
			t.Fatal(err)
		}
		return meta
	}
	for _, name := range []string{"check.PNG", "image"} {
		m := upload(name, tinyPNG)
		if !m.IsImage || m.MIMEType != "image/png" {
			t.Fatalf("expected PNG, got %+v", m)
		}
	}
	if upload("text.png", []byte("plain text")).IsImage {
		t.Fatal("incorrect preview for text")
	}
	m := upload("报告.png", tinyPNG)
	if _, err := store.db.Exec("UPDATE attachments SET mime_type='application/octet-stream' WHERE id=?", m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PostMessage(owner, PostInput{Room: "boa/main", FileIDs: []string{m.ID}}); err != nil {
		t.Fatal(err)
	}
	r, err := store.ReadRoom(owner, "boa/main", ReadOptions{})
	if err != nil || len(r.Messages) == 0 || len(r.Messages[0].Attachments) != 1 || !r.Messages[0].Attachments[0].IsImage {
		t.Fatalf("missing legacy preview: %v", err)
	}
	o, err := store.GetOverview(owner)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range o.RecentMedia {
		if a.ID == m.ID && a.IsImage {
			found = true
		}
	}
	if !found {
		t.Fatal("missing overview image")
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/files/"+m.ID, nil)
	req.Header.Set("Authorization", "Bearer "+tokens["owner"])
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(tinyPNG, data) || res.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected data/type %q %v", res.Header.Get("Content-Type"), err)
	}
}
