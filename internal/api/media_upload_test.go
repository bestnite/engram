package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.nite07.com/nite/engram/internal/media"
	"git.nite07.com/nite/engram/internal/store"
)

// Acceptance for direct media upload over REST and its single-use upload ticket.

func apiPNG(tag string) []byte {
	return append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, []byte(tag)...)
}

func apiAudio(tag string) []byte {
	return append([]byte("ID3"), []byte(tag)...)
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// postMediaMultipart submits a multipart /api/v1/media request; when field is non-empty it is used instead of "file".
func postMediaMultipart(t *testing.T, env *testEnv, key, field, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if field == "" {
		field = "file"
	}
	part, err := w.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	env.router().ServeHTTP(rec, req)
	return rec
}

func decodeMediaUploadResult(t *testing.T, body []byte) MediaUploadResult {
	t.Helper()
	var res MediaUploadResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode media upload result: %v (%s)", err, body)
	}
	return res
}

func countMediaRows(t *testing.T, env *testEnv) int64 {
	t.Helper()
	var n int64
	if err := env.db.Model(&store.Media{}).Count(&n).Error; err != nil {
		t.Fatalf("count media: %v", err)
	}
	return n
}

// countMediaFiles counts regular files under the media root; temp files are cleaned up by Save on every path.
func countMediaFiles(t *testing.T, env *testEnv) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(env.api.media.Root(), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk media root: %v", err)
	}
	return n
}

// TestMediaUploadDirectSuccess checks metadata, storage, uploader registration and audit with the API key id.
func TestMediaUploadDirectSuccess(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_api_ok", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
	raw := apiPNG("direct-ok")

	rec := postMediaMultipart(t, env, key.Plaintext, "file", "pic.png", raw)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/media = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	res := decodeMediaUploadResult(t, rec.Body.Bytes())
	wantSha := sha256Hex(raw)
	if res.Sha256 != wantSha || res.Mime != "image/png" || res.Bytes != int64(len(raw)) || res.URL != "/media/"+wantSha {
		t.Fatalf("result = %+v, want sha %s image/png %d bytes url /media/%s", res, wantSha, len(raw), wantSha)
	}
	row, f, err := env.api.media.Open(context.Background(), wantSha)
	if err != nil {
		t.Fatalf("stored media open: %v", err)
	}
	f.Close()
	if row.Mime != "image/png" || row.Bytes != int64(len(raw)) {
		t.Fatalf("stored row = %+v, want image/png %d bytes", row, len(raw))
	}
	var uploaders int64
	if err := env.db.Model(&store.MediaUploader{}).Where("media_sha = ? AND user_id = ?", wantSha, user.ID).Count(&uploaders).Error; err != nil {
		t.Fatalf("count media_uploaders: %v", err)
	}
	if uploaders != 1 {
		t.Fatalf("media_uploaders rows = %d, want 1", uploaders)
	}
	readable, err := store.MediaAccessibleToUser(context.Background(), env.db, user.ID, wantSha)
	if err != nil || !readable {
		t.Fatalf("MediaAccessibleToUser = %v err %v, want true", readable, err)
	}
	var logs []store.AuditLog
	if err := env.db.Where("action = ?", store.ActionMediaUpload).Find(&logs).Error; err != nil {
		t.Fatalf("load media.upload audit: %v", err)
	}
	if len(logs) != 1 || logs[0].UserID == nil || *logs[0].UserID != user.ID ||
		logs[0].APIKeyID == nil || *logs[0].APIKeyID != key.Key.ID {
		t.Fatalf("audit = %+v, want one media.upload by user %d with key %d", logs, user.ID, key.Key.ID)
	}
	if logs[0].DetailJSON == nil || !strings.Contains(*logs[0].DetailJSON, wantSha) {
		t.Fatalf("audit detail = %v, want it to contain sha %s", logs[0].DetailJSON, wantSha)
	}
}

func TestMediaUploadDirectRejections(t *testing.T) {
	t.Run("scope refusal", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_ro", store.RoleUser)
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeRead}, nil)
		rec := postMediaMultipart(t, env, key.Plaintext, "file", "pic.png", apiPNG("scope"))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("read-only upload = %d, want 403 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), CodeScopeRequired)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("refused upload stored %d media rows, want 0", n)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_missing", store.RoleUser)
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		rec := postMediaMultipart(t, env, key.Plaintext, "other", "pic.png", apiPNG("missing"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("missing file upload = %d, want 400 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), CodeMediaMissingFile)
	})

	t.Run("file over byte limit", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_big", store.RoleUser)
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		t.Setenv(media.EnvMediaMaxBytes, "8")
		rec := postMediaMultipart(t, env, key.Plaintext, "file", "big.png", apiPNG("over-limit"))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized upload = %d, want 413 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), media.CodeTooLarge)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("oversized upload stored %d media rows, want 0", n)
		}
	})

	t.Run("body over multipart cap", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_body_big", store.RoleUser)
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		t.Setenv(media.EnvMediaMaxBytes, "1024")
		raw := bytes.Repeat([]byte("A"), 1024+mediaUploadMultipartOverheadBytes+1024)
		rec := postMediaMultipart(t, env, key.Plaintext, "file", "big.png", raw)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body upload = %d, want 413 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), media.CodeTooLarge)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("oversized body upload stored %d media rows, want 0", n)
		}
	})

	t.Run("quota exceeded", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_quota", store.RoleUser)
		quota := int64(4)
		if err := env.db.Model(&store.User{}).Where("id = ?", user.ID).Update("media_quota_bytes", quota).Error; err != nil {
			t.Fatalf("set media quota: %v", err)
		}
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		rec := postMediaMultipart(t, env, key.Plaintext, "file", "pic.png", apiPNG("quota"))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("over-quota upload = %d, want 413 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), media.CodeQuotaExceeded)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("over-quota upload stored %d media rows, want 0", n)
		}
		if n := countMediaFiles(t, env); n != 0 {
			t.Fatalf("over-quota upload left %d files, want 0", n)
		}
		var logs int64
		env.db.Model(&store.AuditLog{}).Where("action = ?", store.ActionMediaUpload).Count(&logs)
		if logs != 0 {
			t.Fatalf("over-quota upload wrote %d media.upload audit rows, want 0", logs)
		}
	})

	t.Run("dedup does not charge twice", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_api_dedup", store.RoleUser)
		quota := int64(20)
		if err := env.db.Model(&store.User{}).Where("id = ?", user.ID).Update("media_quota_bytes", quota).Error; err != nil {
			t.Fatalf("set media quota: %v", err)
		}
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		raw := append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, []byte("1234567")...) // 15 bytes under a 20-byte quota
		for i := 0; i < 2; i++ {
			rec := postMediaMultipart(t, env, key.Plaintext, "file", "pic.png", raw)
			if rec.Code != http.StatusCreated {
				t.Fatalf("dedup upload %d = %d, want 201 (body %s)", i+1, rec.Code, rec.Body.String())
			}
		}
		if n := countMediaRows(t, env); n != 1 {
			t.Fatalf("dedup stored %d media rows, want 1", n)
		}
	})
}

// mediaTicketPath extracts the router path from a relative or absolute upload URL.
func mediaTicketPath(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse upload url %q: %v", rawURL, err)
	}
	if u.Path == "" {
		t.Fatalf("upload url %q has no path", rawURL)
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery
	}
	return u.Path
}

func postCreateMediaUpload(t *testing.T, env *testEnv, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media/uploads", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	env.router().ServeHTTP(rec, req)
	return rec
}

func issueMediaUploadTicket(t *testing.T, env *testEnv, key, body string) MediaUpload {
	t.Helper()
	rec := postCreateMediaUpload(t, env, key, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/media/uploads = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	var up MediaUpload
	if err := json.Unmarshal(rec.Body.Bytes(), &up); err != nil {
		t.Fatalf("decode media upload ticket: %v (%s)", err, rec.Body.String())
	}
	return up
}

func putMediaTicket(t *testing.T, env *testEnv, rawURL string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, mediaTicketPath(t, rawURL), bytes.NewReader(body))
	rec := httptest.NewRecorder()
	env.router().ServeHTTP(rec, req)
	return rec
}

// TestMediaUploadTicketLifecycle covers issuance fields, digest-only storage, upload without a bearer key,
// audit with the issuing key id and single use.
func TestMediaUploadTicketLifecycle(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_ticket_ok", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)

	up := issueMediaUploadTicket(t, env, key.Plaintext, `{"filename":"pic.png"}`)
	if up.Method != http.MethodPut || !strings.HasPrefix(up.UploadURL, mediaUploadPathPrefix) {
		t.Fatalf("ticket = %+v, want PUT to %s<token>", up, mediaUploadPathPrefix)
	}
	if !up.ExpiresAt.Equal(env.now.Add(mediaUploadTTL)) {
		t.Fatalf("expires_at = %v, want %v", up.ExpiresAt, env.now.Add(mediaUploadTTL))
	}
	if want := media.ResolveMaxBytes(context.Background(), env.db); up.MaxBytes != want || up.MaxBytes <= 0 {
		t.Fatalf("max_bytes = %d, want %d", up.MaxBytes, want)
	}
	plaintext := strings.TrimPrefix(up.UploadURL, mediaUploadPathPrefix)
	var rows []store.ActionToken
	if err := env.db.Where("purpose = ?", mediaUploadPurpose).Find(&rows).Error; err != nil {
		t.Fatalf("load media upload tickets: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("media upload tickets = %d, want 1", len(rows))
	}
	if rows[0].TokenHash != store.HashActionToken(plaintext) || rows[0].TokenHash == plaintext {
		t.Fatalf("stored token hash = %q, want the sha256 digest of the ticket and never the plaintext", rows[0].TokenHash)
	}
	if strings.Contains(rows[0].Payload, plaintext) {
		t.Fatalf("ticket payload leaked the plaintext token: %s", rows[0].Payload)
	}

	raw := apiPNG("ticket-ok")
	rec := putMediaTicket(t, env, up.UploadURL, raw)
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT media ticket = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	res := decodeMediaUploadResult(t, rec.Body.Bytes())
	wantSha := sha256Hex(raw)
	if res.Sha256 != wantSha || res.Mime != "image/png" || res.Bytes != int64(len(raw)) || res.URL != "/media/"+wantSha {
		t.Fatalf("result = %+v, want /media/%s image/png %d bytes", res, wantSha, len(raw))
	}
	var logs []store.AuditLog
	if err := env.db.Where("action = ?", store.ActionMediaUpload).Find(&logs).Error; err != nil {
		t.Fatalf("load media.upload audit: %v", err)
	}
	if len(logs) != 1 || logs[0].UserID == nil || *logs[0].UserID != user.ID ||
		logs[0].APIKeyID == nil || *logs[0].APIKeyID != key.Key.ID {
		t.Fatalf("audit = %+v, want one media.upload by user %d with issuing key %d", logs, user.ID, key.Key.ID)
	}

	// Reusing the same ticket is refused with the invalid-ticket code and stores nothing new.
	replay := putMediaTicket(t, env, up.UploadURL, apiPNG("ticket-replay"))
	if replay.Code != http.StatusNotFound {
		t.Fatalf("replayed ticket = %d, want 404 (body %s)", replay.Code, replay.Body.String())
	}
	assertErrorCode(t, replay.Body.Bytes(), CodeMediaUploadInvalid)
	if n := countMediaRows(t, env); n != 1 {
		t.Fatalf("media rows after replay = %d, want 1", n)
	}
}

func TestMediaUploadTicketAbsoluteURLFromBaseURL(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	env.api.baseURL = "https://example.com"
	user := seedUser(t, env.db, "media_ticket_base", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
	up := issueMediaUploadTicket(t, env, key.Plaintext, "")
	if !strings.HasPrefix(up.UploadURL, "https://example.com"+mediaUploadPathPrefix) {
		t.Fatalf("upload_url = %q, want it rooted at the configured base URL", up.UploadURL)
	}
	rec := putMediaTicket(t, env, up.UploadURL, apiAudio("base-audio"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT absolute ticket URL = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if res := decodeMediaUploadResult(t, rec.Body.Bytes()); res.Mime != "audio/mpeg" {
		t.Fatalf("audio mime = %q, want audio/mpeg", res.Mime)
	}
}

func TestMediaUploadTicketUsesFilenameForClassification(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_ticket_name", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
	up := issueMediaUploadTicket(t, env, key.Plaintext, `{"filename":"note.js"}`)
	rec := putMediaTicket(t, env, up.UploadURL, []byte("console.log(1)"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT ticket = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if res := decodeMediaUploadResult(t, rec.Body.Bytes()); res.Mime != "text/javascript" {
		t.Fatalf("mime = %q, want text/javascript from the ticket filename", res.Mime)
	}
}

// TestMediaUploadTicketRejectsInvalid covers every way a ticket can go bad: one 404 media_upload_invalid code,
// and no media row is written.
func TestMediaUploadTicketRejectsInvalid(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(t *testing.T, env *testEnv, user *store.User, k *store.CreatedAPIKey, uploadURL string) string
	}{
		{name: "replayed", spoil: func(t *testing.T, env *testEnv, _ *store.User, _ *store.CreatedAPIKey, uploadURL string) string {
			if rec := putMediaTicket(t, env, uploadURL, apiPNG("first")); rec.Code != http.StatusCreated {
				t.Fatalf("first ticket upload = %d, want 201 (body %s)", rec.Code, rec.Body.String())
			}
			return uploadURL
		}},
		{name: "expired", spoil: func(_ *testing.T, env *testEnv, _ *store.User, _ *store.CreatedAPIKey, uploadURL string) string {
			later := env.now.Add(mediaUploadTTL)
			env.api.now = func() time.Time { return later }
			return uploadURL
		}},
		{name: "key revoked", spoil: func(t *testing.T, env *testEnv, user *store.User, k *store.CreatedAPIKey, uploadURL string) string {
			if err := env.keys.Revoke(context.Background(), user.ID, k.Key.ID, env.now); err != nil {
				t.Fatalf("revoke key: %v", err)
			}
			return uploadURL
		}},
		{name: "user disabled", spoil: func(t *testing.T, env *testEnv, user *store.User, _ *store.CreatedAPIKey, uploadURL string) string {
			if err := env.db.Model(&store.User{}).Where("id = ?", user.ID).Update("status", store.StatusDisabled).Error; err != nil {
				t.Fatalf("disable user: %v", err)
			}
			return uploadURL
		}},
		{name: "unknown token", spoil: func(_ *testing.T, _ *testEnv, _ *store.User, _ *store.CreatedAPIKey, _ string) string {
			return mediaUploadPathPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, 1000, 1000)
			user := seedUser(t, env.db, "media_bad_"+safeName(tc.name), store.RoleUser)
			k := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
			up := issueMediaUploadTicket(t, env, k.Plaintext, `{}`)
			target := tc.spoil(t, env, user, k, up.UploadURL)
			before := countMediaRows(t, env)
			rec := putMediaTicket(t, env, target, apiPNG("rejected-"+tc.name))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("ticket upload = %d, want 404 (body %s)", rec.Code, rec.Body.String())
			}
			assertErrorCode(t, rec.Body.Bytes(), CodeMediaUploadInvalid)
			if after := countMediaRows(t, env); after != before {
				t.Fatalf("rejected ticket changed media rows %d -> %d, want unchanged", before, after)
			}
		})
	}
}

func TestMediaUploadTicketRejectsExpiredKeyAfterIssuance(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_ticket_keyexp", store.RoleUser)
	expires := env.now.Add(5 * time.Minute)
	k := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, &expires)
	up := issueMediaUploadTicket(t, env, k.Plaintext, `{}`)

	later := env.now.Add(6 * time.Minute)
	env.api.now = func() time.Time { return later }
	rec := putMediaTicket(t, env, up.UploadURL, apiPNG("key-expired"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("upload with expired issuing key = %d, want 404 (body %s)", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, rec.Body.Bytes(), CodeMediaUploadInvalid)
	if n := countMediaRows(t, env); n != 0 {
		t.Fatalf("rejected expired-key ticket wrote %d media rows, want 0", n)
	}
}

func TestMediaUploadTicketRejectsOversizedAndQuota(t *testing.T) {
	t.Run("oversized", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_ticket_big", store.RoleUser)
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		t.Setenv(media.EnvMediaMaxBytes, "16")
		up := issueMediaUploadTicket(t, env, key.Plaintext, `{}`)
		if up.MaxBytes != 16 {
			t.Fatalf("max_bytes = %d, want 16", up.MaxBytes)
		}
		rec := putMediaTicket(t, env, up.UploadURL, apiPNG("ticket-over-limit"))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized ticket upload = %d, want 413 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), media.CodeTooLarge)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("oversized ticket upload wrote %d media rows, want 0", n)
		}
	})

	t.Run("quota exceeded", func(t *testing.T) {
		env := newTestEnv(t, 1000, 1000)
		user := seedUser(t, env.db, "media_ticket_quota", store.RoleUser)
		quota := int64(4)
		if err := env.db.Model(&store.User{}).Where("id = ?", user.ID).Update("media_quota_bytes", quota).Error; err != nil {
			t.Fatalf("set media quota: %v", err)
		}
		key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
		up := issueMediaUploadTicket(t, env, key.Plaintext, `{}`)
		rec := putMediaTicket(t, env, up.UploadURL, apiPNG("ticket-quota"))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("over-quota ticket upload = %d, want 413 (body %s)", rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec.Body.Bytes(), media.CodeQuotaExceeded)
		if n := countMediaRows(t, env); n != 0 {
			t.Fatalf("over-quota ticket upload wrote %d media rows, want 0", n)
		}
		if n := countMediaFiles(t, env); n != 0 {
			t.Fatalf("over-quota ticket upload left %d files, want 0", n)
		}
	})
}

func TestCreateMediaUploadTicketRejects(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_ticket_reject", store.RoleUser)
	readKey := seedKey(t, env.keys, user.ID, []string{store.ScopeRead}, nil)
	writeKey := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)

	cases := []struct {
		name       string
		key        string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"read scope", readKey.Plaintext, `{}`, http.StatusForbidden, CodeScopeRequired},
		{"malformed body", writeKey.Plaintext, `{`, http.StatusBadRequest, CodeInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postCreateMediaUpload(t, env, tc.key, tc.body)
			if rec.Code != tc.wantStatus {
				t.Fatalf("create = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			assertErrorCode(t, rec.Body.Bytes(), tc.wantCode)
		})
	}
	var n int64
	env.db.Model(&store.ActionToken{}).Where("purpose = ?", mediaUploadPurpose).Count(&n)
	if n != 0 {
		t.Fatalf("rejected issuance left %d tickets, want 0", n)
	}
}

// TestUploadedMediaLinkedByNoteWrite covers the note-write normalization: a note referencing the uploaded sha through
// /media/<sha> and [sound:<sha>] stores deck-scoped names, registers media_names, builds media_notes and stays readable.
func TestUploadedMediaLinkedByNoteWrite(t *testing.T) {
	env := newTestEnv(t, 1000, 1000)
	user := seedUser(t, env.db, "media_note_link", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeWrite}, nil)
	imageRaw := apiPNG("note-image")
	audioRaw := apiAudio("note-audio")

	imgRec := postMediaMultipart(t, env, key.Plaintext, "file", "pic.png", imageRaw)
	if imgRec.Code != http.StatusCreated {
		t.Fatalf("image upload = %d, want 201 (body %s)", imgRec.Code, imgRec.Body.String())
	}
	img := decodeMediaUploadResult(t, imgRec.Body.Bytes())
	audRec := postMediaMultipart(t, env, key.Plaintext, "file", "voice.mp3", audioRaw)
	if audRec.Code != http.StatusCreated {
		t.Fatalf("audio upload = %d, want 201 (body %s)", audRec.Code, audRec.Body.String())
	}
	aud := decodeMediaUploadResult(t, audRec.Body.Bytes())

	deck := seedDeck(t, env.db, user.ID)
	nt := createStockNoteType(t, env.db, deck.ID, "basic")
	note := &store.Note{DeckID: deck.ID, NoteTypeID: store.Ptr(nt.ID), CreatedBy: store.Ptr(user.ID), TagsJSON: "[]"}
	ctx := store.WithActor(context.Background(), user.ID)
	fields := map[string]any{
		"front": fmt.Sprintf(`<img src="/media/%s">`, img.Sha256),
		"back":  fmt.Sprintf(`[sound:%s]`, aud.Sha256),
	}
	if _, err := store.NewNoteStore(env.db).Save(ctx, note, fields); err != nil {
		t.Fatalf("save note referencing uploaded media: %v", err)
	}
	stored, err := store.ParseFieldValues(note.FieldsJSON)
	if err != nil {
		t.Fatalf("parse stored note fields: %v", err)
	}
	imageName := img.Sha256 + ".png"
	audioName := aud.Sha256 + ".mp3"
	if stored["front"] != fmt.Sprintf(`<img src="%s">`, imageName) {
		t.Fatalf("stored front = %q, want deck-scoped image name %q", stored["front"], imageName)
	}
	if stored["back"] != "[sound:"+audioName+"]" {
		t.Fatalf("stored back = %q, want deck-scoped audio name %q", stored["back"], audioName)
	}
	for name, sha := range map[string]string{imageName: img.Sha256, audioName: aud.Sha256} {
		row, err := store.NewMediaNameStore(env.db).ByName(ctx, deck.ID, name)
		if err != nil || row.Sha256 != sha {
			t.Fatalf("media_names %q = %+v err %v, want sha %s", name, row, err, sha)
		}
		var mappings int64
		if err := env.db.Model(&store.MediaNote{}).Where("note_id = ? AND media_sha = ?", note.ID, sha).Count(&mappings).Error; err != nil {
			t.Fatalf("count media_notes for %s: %v", sha, err)
		}
		if mappings != 1 {
			t.Fatalf("media_notes rows for %s = %d, want 1", sha, mappings)
		}
		readable, err := store.MediaAccessibleToUser(ctx, env.db, user.ID, sha)
		if err != nil || !readable {
			t.Fatalf("uploaded media %s not readable after note link: readable=%v err=%v", sha, readable, err)
		}
	}
}
