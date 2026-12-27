package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"git.nite07.com/nite/engram/internal/store"
)

func deckStudySettingsPath(deckPublicID string) string {
	return "/api/v1/decks/" + deckPublicID + "/study-settings"
}

type deckStudySettingsResponse struct {
	ID            string `json:"id"`
	NewPerDay     int    `json:"new_per_day"`
	ReviewsPerDay int    `json:"reviews_per_day"`
	Role          string `json:"role"`
}

func decodeDeckStudySettings(t *testing.T, raw []byte) deckStudySettingsResponse {
	t.Helper()
	var resp deckStudySettingsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode deck study settings response: %v (%s)", err, raw)
	}
	return resp
}

type deckCapsAuditDetail struct {
	NewPerDay     int `json:"new_per_day"`
	ReviewsPerDay int `json:"reviews_per_day"`
}

func deckCapsAuditRows(t *testing.T, env *testEnv) []store.AuditLog {
	t.Helper()
	var rows []store.AuditLog
	if err := env.db.Where("action = ?", store.ActionDeckCaps).Order("id ASC").Find(&rows).Error; err != nil {
		t.Fatalf("load %s audit rows: %v", store.ActionDeckCaps, err)
	}
	return rows
}

func decodeDeckCapsAuditDetail(t *testing.T, row store.AuditLog) deckCapsAuditDetail {
	t.Helper()
	if row.DetailJSON == nil {
		t.Fatalf("audit row %d has no detail", row.ID)
	}
	var detail deckCapsAuditDetail
	if err := json.Unmarshal([]byte(*row.DetailJSON), &detail); err != nil {
		t.Fatalf("decode audit detail %q: %v", *row.DetailJSON, err)
	}
	return detail
}

func storedStudySettings(t *testing.T, env *testEnv, userID uint64, deck *store.Deck) (store.DeckCaps, store.StudySettings) {
	t.Helper()
	ctx := context.Background()
	caps, err := store.NewDeckStore(env.db).Caps(ctx, deck.ID)
	if err != nil {
		t.Fatalf("read deck caps: %v", err)
	}
	// StudySettings reads the owner's current limits from a fresh deck row, so pass a reloaded deck rather than the seed value.
	fresh, err := store.NewDeckStore(env.db).ByID(ctx, deck.ID)
	if err != nil {
		t.Fatalf("reload deck: %v", err)
	}
	settings, err := store.NewDeckStore(env.db).StudySettings(ctx, userID, fresh)
	if err != nil {
		t.Fatalf("read study settings for user %d: %v", userID, err)
	}
	return caps, settings
}

func listedDeckCaps(t *testing.T, env *testEnv, key, deckPublicID string) deckStudySettingsResponse {
	t.Helper()
	status, raw := doJSON(t, env.router(), http.MethodGet, "/api/v1/decks", key, "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/decks status = %d (body %s)", status, raw)
	}
	var body struct {
		Decks []deckStudySettingsResponse `json:"decks"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode deck list: %v (%s)", err, raw)
	}
	for _, d := range body.Decks {
		if d.ID == deckPublicID {
			return d
		}
	}
	t.Fatalf("deck %s missing from GET /api/v1/decks: %s", deckPublicID, raw)
	return deckStudySettingsResponse{}
}

// TestDeckStudySettingsREST covers the REST acceptance: the owner changes their own limits, omitted fields
// keep their values, 0 means unlimited, the deck list reads the same values back, the audit row carries the
// API key id and effective detail, and a shared member changes only their own limits.
func TestDeckStudySettingsREST(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	ctx := context.Background()
	owner := seedUser(t, env.db, "study-owner", store.RoleUser)
	reader := seedUser(t, env.db, "study-reader", store.RoleUser)
	editor := seedUser(t, env.db, "study-editor", store.RoleUser)
	deck := seedDeck(t, env.db, owner.ID)
	if err := store.NewDeckStore(env.db).SetCaps(ctx, owner.ID, deck.ID, store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}); err != nil {
		t.Fatalf("SetCaps() error = %v", err)
	}
	grants := store.NewGrantStore(env.db)
	if err := grants.Grant(ctx, deck.ID, reader.ID, store.RoleReader, &owner.ID); err != nil {
		t.Fatalf("Grant(reader) error = %v", err)
	}
	if err := grants.Grant(ctx, deck.ID, editor.ID, store.RoleEditor, &owner.ID); err != nil {
		t.Fatalf("Grant(editor) error = %v", err)
	}
	ownerKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeRead, store.ScopeReview}, nil)
	readerKey := seedKey(t, env.keys, reader.ID, []string{store.ScopeRead, store.ScopeReview}, nil)
	editorKey := seedKey(t, env.keys, editor.ID, []string{store.ScopeRead, store.ScopeReview}, nil)
	router := env.router()
	path := deckStudySettingsPath(deck.PublicID)

	// The owner sets both limits.
	status, raw := doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"new_per_day":3,"reviews_per_day":4}`)
	if status != http.StatusOK {
		t.Fatalf("owner PATCH status = %d, want 200 (body %s)", status, raw)
	}
	resp := decodeDeckStudySettings(t, raw)
	if resp.ID != deck.PublicID || resp.Role != store.RoleOwner || resp.NewPerDay != 3 || resp.ReviewsPerDay != 4 {
		t.Errorf("owner PATCH response = %+v, want deck %s role owner caps 3/4", resp, deck.PublicID)
	}
	if caps, settings := storedStudySettings(t, env, owner.ID, deck); caps != (store.DeckCaps{NewPerDay: 3, ReviewsPerDay: 4}) || settings.Caps != caps {
		t.Errorf("stored owner caps = %+v, settings = %+v, want 3/4", caps, settings.Caps)
	}
	if listed := listedDeckCaps(t, env, ownerKey.Plaintext, deck.PublicID); listed.NewPerDay != 3 || listed.ReviewsPerDay != 4 {
		t.Errorf("owner deck list caps = %d/%d, want 3/4", listed.NewPerDay, listed.ReviewsPerDay)
	}
	audits := deckCapsAuditRows(t, env)
	if len(audits) != 1 {
		t.Fatalf("caps audit rows = %d, want 1", len(audits))
	}
	row := audits[0]
	if row.UserID == nil || *row.UserID != owner.ID || row.APIKeyID == nil || *row.APIKeyID != ownerKey.Key.ID {
		t.Errorf("audit user/key = %v/%v, want %d/%d", row.UserID, row.APIKeyID, owner.ID, ownerKey.Key.ID)
	}
	if row.TargetType == nil || *row.TargetType != "deck" || row.TargetID == nil || *row.TargetID != deck.ID {
		t.Errorf("audit target = %v/%v, want deck/%d", row.TargetType, row.TargetID, deck.ID)
	}
	if detail := decodeDeckCapsAuditDetail(t, row); detail.NewPerDay != 3 || detail.ReviewsPerDay != 4 {
		t.Errorf("audit detail = %+v, want 3/4", detail)
	}

	// Omitting reviews_per_day keeps its previous value.
	status, raw = doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"new_per_day":5}`)
	if status != http.StatusOK {
		t.Fatalf("owner PATCH (omitted reviews) status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.NewPerDay != 5 || resp.ReviewsPerDay != 4 {
		t.Errorf("omitted field response = %d/%d, want 5/4", resp.NewPerDay, resp.ReviewsPerDay)
	}
	if _, settings := storedStudySettings(t, env, owner.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 5, ReviewsPerDay: 4}) {
		t.Errorf("stored caps after omitted field = %+v, want 5/4", settings.Caps)
	}

	// 0 is stored as unlimited, not replaced by the default.
	status, raw = doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"reviews_per_day":0}`)
	if status != http.StatusOK {
		t.Fatalf("owner PATCH (0 reviews) status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.NewPerDay != 5 || resp.ReviewsPerDay != 0 {
		t.Errorf("zero response = %d/%d, want 5/0", resp.NewPerDay, resp.ReviewsPerDay)
	}
	if caps, settings := storedStudySettings(t, env, owner.ID, deck); caps != (store.DeckCaps{NewPerDay: 5, ReviewsPerDay: 0}) || settings.Caps != caps {
		t.Errorf("stored caps with 0 reviews = %+v, settings = %+v, want 5/0", caps, settings.Caps)
	}
	if detail := decodeDeckCapsAuditDetail(t, deckCapsAuditRows(t, env)[2]); detail.NewPerDay != 5 || detail.ReviewsPerDay != 0 {
		t.Errorf("audit detail with 0 reviews = %+v, want 5/0", detail)
	}
	status, raw = doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"new_per_day":0}`)
	if status != http.StatusOK {
		t.Fatalf("owner PATCH (0 new) status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.NewPerDay != 0 || resp.ReviewsPerDay != 0 {
		t.Errorf("zero new response = %d/%d, want 0/0", resp.NewPerDay, resp.ReviewsPerDay)
	}

	// Restore owner limits before testing member isolation.
	status, raw = doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"new_per_day":9,"reviews_per_day":10}`)
	if status != http.StatusOK {
		t.Fatalf("owner restore status = %d, want 200 (body %s)", status, raw)
	}

	// A shared reader changes only their own settings; the owner and editor keep theirs.
	status, raw = doJSON(t, router, http.MethodPatch, path, readerKey.Plaintext, `{"new_per_day":2,"reviews_per_day":3}`)
	if status != http.StatusOK {
		t.Fatalf("reader PATCH status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.Role != store.RoleReader || resp.NewPerDay != 2 || resp.ReviewsPerDay != 3 {
		t.Errorf("reader PATCH response = %+v, want role reader caps 2/3", resp)
	}
	if caps, settings := storedStudySettings(t, env, owner.ID, deck); caps != (store.DeckCaps{NewPerDay: 9, ReviewsPerDay: 10}) || settings.Caps != caps {
		t.Errorf("owner caps after reader change = %+v, settings = %+v, want 9/10", caps, settings.Caps)
	}
	if _, settings := storedStudySettings(t, env, reader.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 2, ReviewsPerDay: 3}) {
		t.Errorf("reader settings after PATCH = %+v, want 2/3", settings.Caps)
	}
	if _, settings := storedStudySettings(t, env, editor.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: store.DefaultNewPerDay, ReviewsPerDay: store.DefaultReviewsPerDay}) {
		t.Errorf("editor settings after reader PATCH = %+v, want defaults %d/%d", settings.Caps, store.DefaultNewPerDay, store.DefaultReviewsPerDay)
	}
	var memberRow store.DeckMemberSetting
	if err := env.db.Where("deck_id = ? AND user_id = ?", deck.ID, reader.ID).First(&memberRow).Error; err != nil {
		t.Fatalf("load reader member settings row: %v", err)
	}
	if memberRow.NewPerDay != 2 || memberRow.ReviewsPerDay != 3 {
		t.Errorf("reader member settings row = %d/%d, want 2/3", memberRow.NewPerDay, memberRow.ReviewsPerDay)
	}
	if listed := listedDeckCaps(t, env, readerKey.Plaintext, deck.PublicID); listed.NewPerDay != 2 || listed.ReviewsPerDay != 3 {
		t.Errorf("reader deck list caps = %d/%d, want 2/3", listed.NewPerDay, listed.ReviewsPerDay)
	}

	// The owner changing their limits leaves the reader's settings alone.
	status, raw = doJSON(t, router, http.MethodPatch, path, ownerKey.Plaintext, `{"reviews_per_day":7}`)
	if status != http.StatusOK {
		t.Fatalf("owner PATCH after reader status = %d, want 200 (body %s)", status, raw)
	}
	if _, settings := storedStudySettings(t, env, reader.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 2, ReviewsPerDay: 3}) {
		t.Errorf("reader settings after owner change = %+v, want 2/3", settings.Caps)
	}
	if _, settings := storedStudySettings(t, env, owner.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 9, ReviewsPerDay: 7}) {
		t.Errorf("owner settings = %+v, want 9/7", settings.Caps)
	}
	// The reader omitting a field keeps their own previous value.
	status, raw = doJSON(t, router, http.MethodPatch, path, readerKey.Plaintext, `{"new_per_day":4}`)
	if status != http.StatusOK {
		t.Fatalf("reader PATCH (omitted reviews) status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.NewPerDay != 4 || resp.ReviewsPerDay != 3 {
		t.Errorf("reader omitted field response = %d/%d, want 4/3", resp.NewPerDay, resp.ReviewsPerDay)
	}

	// An editor may also change their own limits without affecting the others.
	status, raw = doJSON(t, router, http.MethodPatch, path, editorKey.Plaintext, `{"new_per_day":11}`)
	if status != http.StatusOK {
		t.Fatalf("editor PATCH status = %d, want 200 (body %s)", status, raw)
	}
	if resp := decodeDeckStudySettings(t, raw); resp.Role != store.RoleEditor || resp.NewPerDay != 11 || resp.ReviewsPerDay != store.DefaultReviewsPerDay {
		t.Errorf("editor PATCH response = %+v, want role editor caps 11/%d", resp, store.DefaultReviewsPerDay)
	}
	if _, settings := storedStudySettings(t, env, owner.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 9, ReviewsPerDay: 7}) {
		t.Errorf("owner settings after editor change = %+v, want 9/7", settings.Caps)
	}
	if _, settings := storedStudySettings(t, env, reader.ID, deck); settings.Caps != (store.DeckCaps{NewPerDay: 4, ReviewsPerDay: 3}) {
		t.Errorf("reader settings after editor change = %+v, want 4/3", settings.Caps)
	}

	// The audit log records the member's own key id and effective values.
	audits = deckCapsAuditRows(t, env)
	last := audits[len(audits)-1]
	if last.UserID == nil || *last.UserID != editor.ID || last.APIKeyID == nil || *last.APIKeyID != editorKey.Key.ID {
		t.Errorf("last audit user/key = %v/%v, want %d/%d", last.UserID, last.APIKeyID, editor.ID, editorKey.Key.ID)
	}
	if detail := decodeDeckCapsAuditDetail(t, last); detail.NewPerDay != 11 || detail.ReviewsPerDay != store.DefaultReviewsPerDay {
		t.Errorf("last audit detail = %+v, want 11/%d", detail, store.DefaultReviewsPerDay)
	}
}

// TestDeckStudySettingsRESTNegatives covers the rejected requests: missing or invalid input writes nothing
// and audits nothing, a key without the review scope gets scope_required, a non-member gets forbidden,
// and an unknown deck gets not_found.
func TestDeckStudySettingsRESTNegatives(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	ctx := context.Background()
	owner := seedUser(t, env.db, "study-neg-owner", store.RoleUser)
	stranger := seedUser(t, env.db, "study-neg-stranger", store.RoleUser)
	deck := seedDeck(t, env.db, owner.ID)
	if err := store.NewDeckStore(env.db).SetCaps(ctx, owner.ID, deck.ID, store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}); err != nil {
		t.Fatalf("SetCaps() error = %v", err)
	}
	reviewKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeRead, store.ScopeReview}, nil)
	writeKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeRead, store.ScopeWrite}, nil)
	strangerKey := seedKey(t, env.keys, stranger.ID, []string{store.ScopeReview}, nil)
	router := env.router()
	path := deckStudySettingsPath(deck.PublicID)

	cases := []struct {
		name          string
		path, key     string
		body          string
		wantStatus    int
		wantCode      string
		noAuditChange bool
	}{
		{"missing both fields", path, reviewKey.Plaintext, `{}`, http.StatusBadRequest, CodeInvalidRequest, true},
		{"empty body", path, reviewKey.Plaintext, ``, http.StatusBadRequest, CodeInvalidRequest, true},
		{"malformed JSON", path, reviewKey.Plaintext, `{"new_per_day":`, http.StatusBadRequest, CodeInvalidRequest, true},
		{"non-integer value", path, reviewKey.Plaintext, `{"new_per_day":"many"}`, http.StatusBadRequest, CodeInvalidRequest, true},
		{"negative new_per_day", path, reviewKey.Plaintext, `{"new_per_day":-1}`, http.StatusBadRequest, CodeInvalidRequest, true},
		{"negative reviews_per_day", path, reviewKey.Plaintext, `{"new_per_day":1,"reviews_per_day":-2}`, http.StatusBadRequest, CodeInvalidRequest, true},
		{"key without review scope", path, writeKey.Plaintext, `{"new_per_day":1}`, http.StatusForbidden, CodeScopeRequired, false},
		{"non-member", path, strangerKey.Plaintext, `{"new_per_day":1}`, http.StatusForbidden, CodeForbidden, false},
		{"unknown deck", deckStudySettingsPath("01920000-0000-7000-8000-000000000000"), reviewKey.Plaintext, `{"new_per_day":1}`, http.StatusNotFound, CodeNotFound, false},
		{"anonymous", path, "", `{"new_per_day":1}`, http.StatusUnauthorized, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var auditBefore int64
			if tc.noAuditChange {
				if err := env.db.Model(&store.AuditLog{}).Where("action <> ?", "api.request").Count(&auditBefore).Error; err != nil {
					t.Fatalf("count audits before: %v", err)
				}
			}
			status, raw := doJSON(t, router, http.MethodPatch, tc.path, tc.key, tc.body)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", status, tc.wantStatus, raw)
			}
			if tc.wantCode != "" {
				var body struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(raw, &body); err != nil || body.Error.Code != tc.wantCode {
					t.Fatalf("error code = %q, want %q (body %s)", body.Error.Code, tc.wantCode, raw)
				}
			}
			if tc.noAuditChange {
				var auditAfter int64
				if err := env.db.Model(&store.AuditLog{}).Where("action <> ?", "api.request").Count(&auditAfter).Error; err != nil {
					t.Fatalf("count audits after: %v", err)
				}
				if auditAfter != auditBefore {
					t.Errorf("audit rows changed from %d to %d on rejected request", auditBefore, auditAfter)
				}
			}
			if caps, settings := storedStudySettings(t, env, owner.ID, deck); caps != (store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}) || settings.Caps != caps {
				t.Errorf("stored owner caps = %+v, settings = %+v, want 7/8", caps, settings.Caps)
			}
		})
	}
	if audits := deckCapsAuditRows(t, env); len(audits) != 0 {
		t.Errorf("caps audit rows after rejected requests = %d, want 0", len(audits))
	}
}
