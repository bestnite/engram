package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"git.nite07.com/nite/engram/internal/api"
	"git.nite07.com/nite/engram/internal/store"
)

func createStudySettingsKey(t *testing.T, keys *store.APIKeyStore, userID uint64, scopes []string) (string, uint64) {
	t.Helper()
	created, err := keys.Create(context.Background(), store.CreateAPIKeyParams{
		UserID: userID, Name: "study-settings-test", Scopes: scopes,
	})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return created.Plaintext, created.Key.ID
}

func listDeckEntry(t *testing.T, cs *sdkmcp.ClientSession, deckPublicID string) map[string]any {
	t.Helper()
	out, isErr, text := callTool(t, cs, "list_decks", map[string]any{})
	if isErr {
		t.Fatalf("list_decks error: %s", text)
	}
	for _, raw := range out["decks"].([]any) {
		entry := raw.(map[string]any)
		if entry["id"] == deckPublicID {
			return entry
		}
	}
	t.Fatalf("deck %s missing from list_decks: %v", deckPublicID, out)
	return nil
}

func studyCapsOf(t *testing.T, entry map[string]any) (int, int) {
	t.Helper()
	newPerDay, ok := entry["new_per_day"].(float64)
	if !ok {
		t.Fatalf("new_per_day = %v, want a number", entry["new_per_day"])
	}
	reviewsPerDay, ok := entry["reviews_per_day"].(float64)
	if !ok {
		t.Fatalf("reviews_per_day = %v, want a number", entry["reviews_per_day"])
	}
	return int(newPerDay), int(reviewsPerDay)
}

// TestUpdateDeckSettingsMatchesREST: update_deck_settings and REST PATCH /api/v1/decks/:id/study-settings
// return the same shape, list_decks reflects the new values, omitted fields stay unchanged, and 0 means unlimited.
func TestUpdateDeckSettingsMatchesREST(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	owner := seedUser(t, db, "study-mcp-owner")
	deck := seedDeck(t, db, owner.ID)
	if err := store.NewDeckStore(db).SetCaps(context.Background(), owner.ID, deck.ID, store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}); err != nil {
		t.Fatalf("SetCaps() error = %v", err)
	}
	key, keyID := createStudySettingsKey(t, keys, owner.ID, []string{store.ScopeRead, store.ScopeReview})
	cs := connect(t, ts.URL, key)

	out, isErr, text := callTool(t, cs, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 3, "reviews_per_day": 4,
	})
	if isErr {
		t.Fatalf("update_deck_settings error: %s", text)
	}
	if out["id"] != deck.PublicID || out["role"] != store.RoleOwner || out["new_per_day"] != float64(3) || out["reviews_per_day"] != float64(4) {
		t.Errorf("update_deck_settings = %v, want deck %s role owner caps 3/4", out, deck.PublicID)
	}
	if entry := listDeckEntry(t, cs, deck.PublicID); entry["new_per_day"] != float64(3) || entry["reviews_per_day"] != float64(4) {
		t.Errorf("list_decks after update = %v, want caps 3/4", entry)
	}
	if caps, err := store.NewDeckStore(db).Caps(context.Background(), deck.ID); err != nil || caps != (store.DeckCaps{NewPerDay: 3, ReviewsPerDay: 4}) {
		t.Errorf("stored caps = %+v (err %v), want 3/4", caps, err)
	}
	var audits []store.AuditLog
	if err := db.Where("action = ?", store.ActionDeckCaps).Order("id ASC").Find(&audits).Error; err != nil {
		t.Fatalf("load caps audits: %v", err)
	}
	if len(audits) != 1 {
		t.Fatalf("caps audits = %d, want 1", len(audits))
	}
	if audits[0].UserID == nil || *audits[0].UserID != owner.ID || audits[0].APIKeyID == nil || *audits[0].APIKeyID != keyID {
		t.Errorf("audit user/key = %v/%v, want %d/%d", audits[0].UserID, audits[0].APIKeyID, owner.ID, keyID)
	}
	if audits[0].DetailJSON == nil {
		t.Fatalf("audit detail is empty, want 3/4")
	}
	var detail struct {
		NewPerDay     int `json:"new_per_day"`
		ReviewsPerDay int `json:"reviews_per_day"`
	}
	if err := json.Unmarshal([]byte(*audits[0].DetailJSON), &detail); err != nil || detail.NewPerDay != 3 || detail.ReviewsPerDay != 4 {
		t.Errorf("audit detail = %q (err %v), want 3/4", *audits[0].DetailJSON, err)
	}

	// The REST endpoint answers the same body for the same values.
	status, restOut := rest(t, ts.URL, http.MethodPatch, "/api/v1/decks/"+deck.PublicID+"/study-settings", key, `{"new_per_day":3,"reviews_per_day":4}`)
	if status != http.StatusOK {
		t.Fatalf("REST PATCH status = %d, want 200 (%v)", status, restOut)
	}
	if !reflect.DeepEqual(out, restOut) {
		t.Errorf("update_deck_settings = %v, REST PATCH = %v, want the same shape", out, restOut)
	}

	// Omitting reviews_per_day keeps its previous value.
	out, isErr, text = callTool(t, cs, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 5,
	})
	if isErr {
		t.Fatalf("update_deck_settings (omitted reviews) error: %s", text)
	}
	if out["new_per_day"] != float64(5) || out["reviews_per_day"] != float64(4) {
		t.Errorf("omitted field result = %v, want caps 5/4", out)
	}
	if entry := listDeckEntry(t, cs, deck.PublicID); entry["new_per_day"] != float64(5) || entry["reviews_per_day"] != float64(4) {
		t.Errorf("list_decks after omitted field = %v, want caps 5/4", entry)
	}

	// 0 is accepted as unlimited.
	out, isErr, text = callTool(t, cs, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "reviews_per_day": 0,
	})
	if isErr {
		t.Fatalf("update_deck_settings (0 reviews) error: %s", text)
	}
	if out["new_per_day"] != float64(5) || out["reviews_per_day"] != float64(0) {
		t.Errorf("zero reviews result = %v, want caps 5/0", out)
	}
	out, isErr, text = callTool(t, cs, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 0,
	})
	if isErr {
		t.Fatalf("update_deck_settings (0 new) error: %s", text)
	}
	if out["new_per_day"] != float64(0) || out["reviews_per_day"] != float64(0) {
		t.Errorf("zero new result = %v, want caps 0/0", out)
	}
	if entry := listDeckEntry(t, cs, deck.PublicID); entry["new_per_day"] != float64(0) || entry["reviews_per_day"] != float64(0) {
		t.Errorf("list_decks after zero values = %v, want caps 0/0", entry)
	}
}

// TestUpdateDeckSettingsPerUser: the owner and a shared member each change only their own limits through MCP.
func TestUpdateDeckSettingsPerUser(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	owner := seedUser(t, db, "study-mcp-share-owner")
	member := seedUser(t, db, "study-mcp-share-member")
	deck := seedDeck(t, db, owner.ID)
	ctx := context.Background()
	if err := store.NewDeckStore(db).SetCaps(ctx, owner.ID, deck.ID, store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}); err != nil {
		t.Fatalf("SetCaps() error = %v", err)
	}
	if err := store.NewGrantStore(db).Grant(ctx, deck.ID, member.ID, store.RoleReader, &owner.ID); err != nil {
		t.Fatalf("Grant() error = %v", err)
	}
	ownerKey, _ := createStudySettingsKey(t, keys, owner.ID, []string{store.ScopeRead, store.ScopeReview})
	memberKey, _ := createStudySettingsKey(t, keys, member.ID, []string{store.ScopeRead, store.ScopeReview})
	ownerCS := connect(t, ts.URL, ownerKey)
	memberCS := connect(t, ts.URL, memberKey)

	if entry := listDeckEntry(t, ownerCS, deck.PublicID); entry["new_per_day"] != float64(7) || entry["reviews_per_day"] != float64(8) {
		t.Fatalf("owner initial list = %v, want caps 7/8", entry)
	}
	if entry := listDeckEntry(t, memberCS, deck.PublicID); entry["new_per_day"] != float64(store.DefaultNewPerDay) || entry["reviews_per_day"] != float64(store.DefaultReviewsPerDay) {
		t.Fatalf("member initial list = %v, want default caps %d/%d", entry, store.DefaultNewPerDay, store.DefaultReviewsPerDay)
	}

	if _, isErr, text := callTool(t, ownerCS, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 3, "reviews_per_day": 4,
	}); isErr {
		t.Fatalf("owner update_deck_settings error: %s", text)
	}
	if entry := listDeckEntry(t, ownerCS, deck.PublicID); entry["new_per_day"] != float64(3) || entry["reviews_per_day"] != float64(4) {
		t.Errorf("owner list after owner change = %v, want caps 3/4", entry)
	}
	if entry := listDeckEntry(t, memberCS, deck.PublicID); entry["new_per_day"] != float64(store.DefaultNewPerDay) || entry["reviews_per_day"] != float64(store.DefaultReviewsPerDay) {
		t.Errorf("member list after owner change = %v, want default caps %d/%d", entry, store.DefaultNewPerDay, store.DefaultReviewsPerDay)
	}

	out, isErr, text := callTool(t, memberCS, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 2, "reviews_per_day": 6,
	})
	if isErr {
		t.Fatalf("member update_deck_settings error: %s", text)
	}
	if out["role"] != store.RoleReader || out["new_per_day"] != float64(2) || out["reviews_per_day"] != float64(6) {
		t.Errorf("member update_deck_settings = %v, want role reader caps 2/6", out)
	}
	if entry := listDeckEntry(t, memberCS, deck.PublicID); entry["new_per_day"] != float64(2) || entry["reviews_per_day"] != float64(6) {
		t.Errorf("member list after member change = %v, want caps 2/6", entry)
	}
	if entry := listDeckEntry(t, ownerCS, deck.PublicID); entry["new_per_day"] != float64(3) || entry["reviews_per_day"] != float64(4) {
		t.Errorf("owner list after member change = %v, want caps 3/4", entry)
	}
	if caps, err := store.NewDeckStore(db).Caps(ctx, deck.ID); err != nil || caps != (store.DeckCaps{NewPerDay: 3, ReviewsPerDay: 4}) {
		t.Errorf("owner deck caps after member change = %+v (err %v), want 3/4", caps, err)
	}
	var memberRow store.DeckMemberSetting
	if err := db.Where("deck_id = ? AND user_id = ?", deck.ID, member.ID).First(&memberRow).Error; err != nil {
		t.Fatalf("load member settings row: %v", err)
	}
	if memberRow.NewPerDay != 2 || memberRow.ReviewsPerDay != 6 {
		t.Errorf("member settings row = %d/%d, want 2/6", memberRow.NewPerDay, memberRow.ReviewsPerDay)
	}

	// The owner changing only reviews leaves the member's own limits untouched, and vice versa.
	if _, isErr, text := callTool(t, ownerCS, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "reviews_per_day": 9,
	}); isErr {
		t.Fatalf("owner second update error: %s", text)
	}
	if entry := listDeckEntry(t, memberCS, deck.PublicID); entry["new_per_day"] != float64(2) || entry["reviews_per_day"] != float64(6) {
		t.Errorf("member list after owner second change = %v, want caps 2/6", entry)
	}
	if _, isErr, text := callTool(t, memberCS, "update_deck_settings", map[string]any{
		"deck_id": deck.PublicID, "new_per_day": 0,
	}); isErr {
		t.Fatalf("member second update error: %s", text)
	}
	if entry := listDeckEntry(t, memberCS, deck.PublicID); entry["new_per_day"] != float64(0) || entry["reviews_per_day"] != float64(6) {
		t.Errorf("member list after zero new = %v, want caps 0/6", entry)
	}
	if entry := listDeckEntry(t, ownerCS, deck.PublicID); entry["new_per_day"] != float64(3) || entry["reviews_per_day"] != float64(9) {
		t.Errorf("owner list after member zero = %v, want caps 3/9", entry)
	}
}

// TestUpdateDeckSettingsNegatives: missing scope, invalid values, unknown deck and non-member failures keep the stored values intact.
func TestUpdateDeckSettingsNegatives(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	owner := seedUser(t, db, "study-mcp-neg-owner")
	stranger := seedUser(t, db, "study-mcp-neg-stranger")
	deck := seedDeck(t, db, owner.ID)
	ctx := context.Background()
	if err := store.NewDeckStore(db).SetCaps(ctx, owner.ID, deck.ID, store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}); err != nil {
		t.Fatalf("SetCaps() error = %v", err)
	}
	ownerKey, _ := createStudySettingsKey(t, keys, owner.ID, []string{store.ScopeRead, store.ScopeReview})
	writeKey, _ := createStudySettingsKey(t, keys, owner.ID, []string{store.ScopeRead, store.ScopeWrite})
	strangerKey, _ := createStudySettingsKey(t, keys, stranger.ID, []string{store.ScopeReview})
	ownerCS := connect(t, ts.URL, ownerKey)
	writeCS := connect(t, ts.URL, writeKey)
	strangerCS := connect(t, ts.URL, strangerKey)

	cases := []struct {
		name          string
		cs            *sdkmcp.ClientSession
		args          map[string]any
		wantCode      string
		noAuditChange bool
	}{
		{"key without review scope", writeCS, map[string]any{"deck_id": deck.PublicID, "new_per_day": 1}, api.CodeScopeRequired, false},
		{"non-member", strangerCS, map[string]any{"deck_id": deck.PublicID, "new_per_day": 1}, api.CodeForbidden, false},
		{"unknown deck", ownerCS, map[string]any{"deck_id": "01920000-0000-7000-8000-000000000000", "new_per_day": 1}, api.CodeNotFound, false},
		{"missing both fields", ownerCS, map[string]any{"deck_id": deck.PublicID}, api.CodeInvalidRequest, true},
		{"negative new_per_day", ownerCS, map[string]any{"deck_id": deck.PublicID, "new_per_day": -1}, api.CodeInvalidRequest, true},
		{"negative reviews_per_day", ownerCS, map[string]any{"deck_id": deck.PublicID, "reviews_per_day": -2}, api.CodeInvalidRequest, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var auditBefore int64
			if tc.noAuditChange {
				if err := db.Model(&store.AuditLog{}).Where("action <> ?", "api.request").Count(&auditBefore).Error; err != nil {
					t.Fatalf("count audits before: %v", err)
				}
			}
			_, isErr, text := callTool(t, tc.cs, "update_deck_settings", tc.args)
			if !isErr || !strings.Contains(text, tc.wantCode) {
				t.Fatalf("isErr=%v text=%q, want an error mentioning %s", isErr, text, tc.wantCode)
			}
			if tc.noAuditChange {
				var auditAfter int64
				if err := db.Model(&store.AuditLog{}).Where("action <> ?", "api.request").Count(&auditAfter).Error; err != nil {
					t.Fatalf("count audits after: %v", err)
				}
				if auditAfter != auditBefore {
					t.Errorf("audit rows changed from %d to %d on rejected request", auditBefore, auditAfter)
				}
			}
			caps, err := store.NewDeckStore(db).Caps(ctx, deck.ID)
			if err != nil || caps != (store.DeckCaps{NewPerDay: 7, ReviewsPerDay: 8}) {
				t.Errorf("stored caps = %+v (err %v), want 7/8", caps, err)
			}
		})
	}
	var capsAudits int64
	if err := db.Model(&store.AuditLog{}).Where("action = ?", store.ActionDeckCaps).Count(&capsAudits).Error; err != nil {
		t.Fatalf("count caps audits: %v", err)
	}
	if capsAudits != 0 {
		t.Errorf("caps audit rows after rejected calls = %d, want 0", capsAudits)
	}
}
