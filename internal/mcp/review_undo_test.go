package mcp

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"git.nite07.com/nite/engram/internal/api"
	"git.nite07.com/nite/engram/internal/store"
)

// seedUndoCard creates one basic card in deck through the note store so it has a valid note type and template.
func seedUndoCard(t *testing.T, db *gorm.DB, deckID uint64, front string) store.Card {
	t.Helper()
	note := &store.Note{DeckID: deckID, NoteTypeID: store.Ptr(stockNoteTypeID(t, db, deckID, "basic"))}
	if _, err := store.NewNoteStore(db).Create(context.Background(), note, map[string]any{"front": front, "back": "a"}); err != nil {
		t.Fatalf("create note: %v", err)
	}
	var card store.Card
	if err := db.Where("note_id = ?", note.ID).First(&card).Error; err != nil {
		t.Fatalf("load card: %v", err)
	}
	return card
}

// submitReviewViaREST grades one card through POST /api/v1/review and returns the decoded response map.
func submitReviewViaREST(t *testing.T, base, key, cardID string, expectedVersion int) map[string]any {
	t.Helper()
	body := fmt.Sprintf(`{"card_id":%q,"rating":3,"expected_version":%d}`, cardID, expectedVersion)
	status, out := rest(t, base, http.MethodPost, "/api/v1/review", key, body)
	if status != http.StatusOK {
		t.Fatalf("POST /api/v1/review status = %d body %v", status, out)
	}
	return out
}

// withoutCardID copies a response map without card_id, for comparing results of two cards.
func withoutCardID(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "card_id" {
			continue
		}
		out[k] = v
	}
	return out
}

// TestUndoReviewTool covers the MCP undo_review tool: it shares the service with REST POST /api/v1/reviews/undo, so
// an MCP undo and a REST undo on separate cards produce the same result and the same database effects. It also covers
// the negative cases: missing scope, another account's card, a second undo with no review and a stale expected_version.
func TestUndoReviewTool(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	u := seedUser(t, db, "undo-mcp")
	deck := seedDeck(t, db, u.ID)
	cardMCP := seedUndoCard(t, db, deck.ID, "mcp q")
	cardREST := seedUndoCard(t, db, deck.ID, "rest q")
	cardStale := seedUndoCard(t, db, deck.ID, "stale q")
	key := newKey(t, keys, u.ID, []string{store.ScopeRead, store.ScopeReview})
	cs := connect(t, ts.URL, key)

	foundUndo := false
	for _, name := range toolNames(t, cs) {
		if name == "undo_review" {
			foundUndo = true
		}
	}
	if !foundUndo {
		t.Fatalf("tools/list for a review-scope key does not include undo_review")
	}

	reviewedMCP := submitReviewViaREST(t, ts.URL, key, cardMCP.PublicID, 0)
	versionMCP := int(reviewedMCP["version"].(float64))
	reviewedREST := submitReviewViaREST(t, ts.URL, key, cardREST.PublicID, 0)
	versionREST := int(reviewedREST["version"].(float64))
	reviewedStale := submitReviewViaREST(t, ts.URL, key, cardStale.PublicID, 0)
	versionStale := int(reviewedStale["version"].(float64))

	mcpOut, isErr, text := callTool(t, cs, "undo_review", map[string]any{
		"card_id": cardMCP.PublicID, "expected_version": versionMCP,
	})
	if isErr {
		t.Fatalf("undo_review error: %s", text)
	}
	restStatus, restOut := rest(t, ts.URL, http.MethodPost, "/api/v1/reviews/undo", key,
		fmt.Sprintf(`{"card_id":%q,"expected_version":%d}`, cardREST.PublicID, versionREST))
	if restStatus != http.StatusOK {
		t.Fatalf("POST /api/v1/reviews/undo status = %d body %v", restStatus, restOut)
	}

	for _, tc := range []struct {
		name    string
		out     map[string]any
		card    store.Card
		version int
	}{
		{"mcp", mcpOut, cardMCP, versionMCP},
		{"rest", restOut, cardREST, versionREST},
	} {
		if tc.out["card_id"] != tc.card.PublicID {
			t.Errorf("%s card_id = %v, want %s", tc.name, tc.out["card_id"], tc.card.PublicID)
		}
		if tc.out["state"] != store.CardStateNew {
			t.Errorf("%s state = %v, want %s", tc.name, tc.out["state"], store.CardStateNew)
		}
		if tc.out["due_at"] != nil {
			t.Errorf("%s due_at = %v, want nil", tc.name, tc.out["due_at"])
		}
		if tc.out["version"] != float64(tc.version+1) {
			t.Errorf("%s version = %v, want %d", tc.name, tc.out["version"], tc.version+1)
		}
		if tc.out["stability"] != nil {
			t.Errorf("%s stability = %v, want nil", tc.name, tc.out["stability"])
		}
	}
	if !reflect.DeepEqual(withoutCardID(mcpOut), withoutCardID(restOut)) {
		t.Errorf("undo_review MCP=%v REST=%v, want equivalent results", mcpOut, restOut)
	}

	for _, tc := range []struct {
		name    string
		card    store.Card
		version int
	}{
		{"mcp", cardMCP, versionMCP},
		{"rest", cardREST, versionREST},
	} {
		var reviews int64
		db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", tc.card.ID, u.ID).Count(&reviews)
		if reviews != 0 {
			t.Errorf("%s undo left %d review rows, want 0", tc.name, reviews)
		}
		var state store.CardState
		if err := db.Where("card_id = ? AND user_id = ?", tc.card.ID, u.ID).First(&state).Error; err != nil {
			t.Fatalf("%s load restored state: %v", tc.name, err)
		}
		if state.State != store.CardStateNew || state.DueAt != nil || state.Version != tc.version+1 {
			t.Errorf("%s restored state = %+v, want state new, no due time, version %d", tc.name, state, tc.version+1)
		}
		var audits int64
		db.Model(&store.AuditLog{}).Where("action = ? AND target_id = ?", store.ActionReviewUndo, tc.card.ID).Count(&audits)
		if audits != 1 {
			t.Errorf("%s review.undo audit rows = %d, want 1", tc.name, audits)
		}
	}

	// A second undo with no review left returns conflict and changes nothing.
	_, isErr, text = callTool(t, cs, "undo_review", map[string]any{
		"card_id": cardMCP.PublicID, "expected_version": versionMCP + 1,
	})
	if !isErr || !strings.HasPrefix(text, api.CodeConflict+":") {
		t.Errorf("second undo isErr=%v text=%q, want conflict error", isErr, text)
	}

	// A stale expected_version returns version_conflict and keeps the review row.
	_, isErr, text = callTool(t, cs, "undo_review", map[string]any{
		"card_id": cardStale.PublicID, "expected_version": versionStale + 1,
	})
	if !isErr || !strings.Contains(text, api.CodeVersionConflict) {
		t.Errorf("stale undo isErr=%v text=%q, want %s", isErr, text, api.CodeVersionConflict)
	}
	var staleReviews int64
	db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", cardStale.ID, u.ID).Count(&staleReviews)
	if staleReviews != 1 {
		t.Errorf("reviews after stale undo = %d, want 1 (no deletion)", staleReviews)
	}
	var staleState store.CardState
	if err := db.Where("card_id = ? AND user_id = ?", cardStale.ID, u.ID).First(&staleState).Error; err != nil {
		t.Fatalf("load stale card state: %v", err)
	}
	if staleState.Version != versionStale {
		t.Errorf("state version after stale undo = %d, want %d", staleState.Version, versionStale)
	}
	var staleAudits int64
	db.Model(&store.AuditLog{}).Where("action = ? AND target_id = ?", store.ActionReviewUndo, cardStale.ID).Count(&staleAudits)
	if staleAudits != 0 {
		t.Errorf("stale undo wrote %d review.undo audit rows, want 0", staleAudits)
	}

	// A key without the review scope is refused with scope_required.
	readOnly := connect(t, ts.URL, newKey(t, keys, u.ID, []string{store.ScopeRead}))
	_, isErr, text = callTool(t, readOnly, "undo_review", map[string]any{
		"card_id": cardStale.PublicID, "expected_version": versionStale,
	})
	if !isErr || !strings.Contains(text, api.CodeScopeRequired) {
		t.Errorf("read-only undo isErr=%v text=%q, want %s", isErr, text, api.CodeScopeRequired)
	}
	db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", cardStale.ID, u.ID).Count(&staleReviews)
	if staleReviews != 1 {
		t.Errorf("review rows after scope refusal = %d, want 1", staleReviews)
	}

	// Another account's card is refused with forbidden and never reaches the undo.
	stranger := seedUser(t, db, "undo-mcp-stranger")
	strangerDeck := seedDeck(t, db, stranger.ID)
	strangerCard := seedUndoCard(t, db, strangerDeck.ID, "stranger q")
	_, isErr, text = callTool(t, cs, "undo_review", map[string]any{
		"card_id": strangerCard.PublicID, "expected_version": 0,
	})
	if !isErr || !strings.Contains(text, api.CodeForbidden) {
		t.Errorf("foreign card undo isErr=%v text=%q, want %s", isErr, text, api.CodeForbidden)
	}
	var foreignStates int64
	db.Model(&store.CardState{}).Where("card_id = ?", strangerCard.ID).Count(&foreignStates)
	if foreignStates != 0 {
		t.Errorf("foreign undo wrote %d card state rows, want 0", foreignStates)
	}

	// Invalid input is refused by the shared service.
	_, isErr, text = callTool(t, cs, "undo_review", map[string]any{"card_id": "   "})
	if !isErr || !strings.Contains(text, api.CodeInvalidRequest) {
		t.Errorf("blank card_id isErr=%v text=%q, want %s", isErr, text, api.CodeInvalidRequest)
	}
	_, isErr, text = callTool(t, cs, "undo_review", map[string]any{"card_id": "01a00000-0000-7000-8000-000000000000"})
	if !isErr || !strings.Contains(text, api.CodeNotFound) {
		t.Errorf("unknown card undo isErr=%v text=%q, want %s", isErr, text, api.CodeNotFound)
	}
}
