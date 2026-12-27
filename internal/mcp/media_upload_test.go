package mcp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"git.nite07.com/nite/engram/internal/store"
)

// Acceptance for create_media_upload: the ticket it issues uses the same service method as REST, and the raw bytes
// are PUT straight to the returned URL without credentials.

func TestCreateMediaUploadThenPut(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	u := seedUser(t, db, "mcp_media_upload")
	key := newKey(t, keys, u.ID, []string{store.ScopeRead, store.ScopeWrite})
	cs := connect(t, ts.URL, key)

	out, isErr, text := callTool(t, cs, "create_media_upload", map[string]any{"filename": "pic.png"})
	if isErr {
		t.Fatalf("create_media_upload error: %s", text)
	}
	uploadURL, _ := out["upload_url"].(string)
	if out["method"] != http.MethodPut || !strings.HasPrefix(uploadURL, "/api/v1/media/uploads/") {
		t.Fatalf("create_media_upload = %v, want a PUT upload URL under /api/v1/media/uploads/", out)
	}
	if expires, _ := out["expires_at"].(string); expires == "" {
		t.Fatalf("create_media_upload missing expires_at: %v", out)
	}
	if maxBytes, _ := out["max_bytes"].(float64); maxBytes <= 0 {
		t.Fatalf("create_media_upload max_bytes = %v, want positive", out["max_bytes"])
	}

	fullURL := uploadURL
	if strings.HasPrefix(uploadURL, "/") {
		fullURL = ts.URL + uploadURL
	}
	raw := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, []byte("mcp-media")...)
	req, err := http.NewRequest(http.MethodPut, fullURL, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT media upload: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT upload = %d, want 201 (body %s)", resp.StatusCode, body)
	}
	var saved struct {
		Sha256 string `json:"sha256"`
		Mime   string `json:"mime"`
		Bytes  int64  `json:"bytes"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal(body, &saved); err != nil {
		t.Fatalf("decode upload result: %v (%s)", err, body)
	}
	if saved.Sha256 == "" || saved.Mime != "image/png" || saved.Bytes != int64(len(raw)) || saved.URL != "/media/"+saved.Sha256 {
		t.Fatalf("upload result = %+v, want image/png %d bytes and /media/<sha256>", saved, len(raw))
	}

	// Single-use: replaying the same URL is refused.
	replayReq, err := http.NewRequest(http.MethodPut, fullURL, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new replay request: %v", err)
	}
	replayResp, err := http.DefaultClient.Do(replayReq)
	if err != nil {
		t.Fatalf("replay PUT: %v", err)
	}
	defer replayResp.Body.Close()
	replayBody, _ := io.ReadAll(replayResp.Body)
	if replayResp.StatusCode != http.StatusNotFound {
		t.Fatalf("replayed upload = %d, want 404 (body %s)", replayResp.StatusCode, replayBody)
	}
	if !strings.Contains(string(replayBody), "media_upload_invalid") {
		t.Fatalf("replayed upload body = %s, want media_upload_invalid", replayBody)
	}
}

func TestCreateMediaUploadRequiresWriteScope(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	u := seedUser(t, db, "mcp_media_ro")
	key := newKey(t, keys, u.ID, []string{store.ScopeRead})
	cs := connect(t, ts.URL, key)

	_, isErr, text := callTool(t, cs, "create_media_upload", map[string]any{})
	if !isErr || !strings.Contains(text, "scope_required") {
		t.Fatalf("read-only create_media_upload = (isErr=%v, %q), want scope_required", isErr, text)
	}
	var n int64
	db.Model(&store.ActionToken{}).Count(&n)
	if n != 0 {
		t.Fatalf("rejected issuance left %d tickets, want 0", n)
	}
}
