package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"git.nite07.com/nite/engram/internal/store"
)

// submitReviewForUndo submits one self-rated review through REST POST /api/v1/review and returns the decoded result.
func submitReviewForUndo(t *testing.T, router http.Handler, key, cardID string, expectedVersion int) SubmitReviewResult {
	t.Helper()
	body := fmt.Sprintf(`{"card_id":%q,"rating":3,"expected_version":%d}`, cardID, expectedVersion)
	status, raw := doJSON(t, router, http.MethodPost, "/api/v1/review", key, body)
	if status != http.StatusOK {
		t.Fatalf("POST /api/v1/review status = %d, want 200 (body %s)", status, raw)
	}
	var res SubmitReviewResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("decode review result: %v (body %s)", err, raw)
	}
	return res
}

// cardOfNote loads the card generated for a note, failing the test when none exists.
func cardOfNote(t *testing.T, env *testEnv, noteID uint64) store.Card {
	t.Helper()
	var card store.Card
	if err := env.db.Where("note_id = ?", noteID).First(&card).Error; err != nil {
		t.Fatalf("load card of note %d: %v", noteID, err)
	}
	return card
}

// TestReviewUndoREST covers POST /api/v1/reviews/undo: it undoes the caller's last review through the shared service,
// returns the restored card state, deletes the review row, writes the audit row, and rejects a second undo and a stale version.
func TestReviewUndoREST(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	owner := seedUser(t, env.db, "undo_rest_owner", store.RoleUser)
	_, note := newDeckWithNote(t, env, owner.ID)
	card := cardOfNote(t, env, note.ID)
	key := seedKey(t, env.keys, owner.ID, []string{store.ScopeReview}, nil).Plaintext
	router := env.router()

	reviewed := submitReviewForUndo(t, router, key, card.PublicID, 0)
	if reviewed.CardID != card.PublicID || reviewed.Version == 0 {
		t.Fatalf("submit result = %+v, want card %s with a nonzero version", reviewed, card.PublicID)
	}
	var reviews int64
	env.db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", card.ID, owner.ID).Count(&reviews)
	if reviews != 1 {
		t.Fatalf("reviews after submit = %d, want 1", reviews)
	}

	status, raw := doJSON(t, router, http.MethodPost, "/api/v1/reviews/undo", key,
		fmt.Sprintf(`{"card_id":%q,"expected_version":%d}`, card.PublicID, reviewed.Version))
	if status != http.StatusOK {
		t.Fatalf("POST /api/v1/reviews/undo status = %d, want 200 (body %s)", status, raw)
	}
	var result UndoReviewResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode undo result: %v (body %s)", err, raw)
	}
	want := UndoReviewResult{
		CardID:    card.PublicID,
		State:     store.CardStateNew,
		DueAt:     nil,
		Version:   reviewed.Version + 1,
		Stability: nil,
	}
	if !reflect.DeepEqual(result, want) {
		t.Errorf("undo result = %+v, want %+v", result, want)
	}

	env.db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", card.ID, owner.ID).Count(&reviews)
	if reviews != 0 {
		t.Errorf("reviews after undo = %d, want 0", reviews)
	}
	var restored store.CardState
	if err := env.db.Where("card_id = ? AND user_id = ?", card.ID, owner.ID).First(&restored).Error; err != nil {
		t.Fatalf("load restored state: %v", err)
	}
	if restored.State != store.CardStateNew || restored.DueAt != nil || restored.Version != reviewed.Version+1 {
		t.Errorf("restored state = %+v, want state new, no due time, version %d", restored, reviewed.Version+1)
	}
	var audits int64
	env.db.Model(&store.AuditLog{}).Where("action = ?", store.ActionReviewUndo).Count(&audits)
	if audits != 1 {
		t.Errorf("review.undo audit rows = %d, want 1", audits)
	}

	// With no review left, a second undo using the restored version returns 409 conflict and changes nothing.
	status, raw = doJSON(t, router, http.MethodPost, "/api/v1/reviews/undo", key,
		fmt.Sprintf(`{"card_id":%q,"expected_version":%d}`, card.PublicID, restored.Version))
	if status != http.StatusConflict {
		t.Fatalf("second undo status = %d, want 409 conflict (body %s)", status, raw)
	}
	assertErrorCode(t, raw, CodeConflict)
	env.db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", card.ID, owner.ID).Count(&reviews)
	env.db.Model(&store.AuditLog{}).Where("action = ?", store.ActionReviewUndo).Count(&audits)
	if reviews != 0 || audits != 1 {
		t.Errorf("second undo changed data: reviews=%d audits=%d, want 0/1", reviews, audits)
	}

	// A stale expected_version on another card returns 409 version_conflict and deletes no review.
	_, secondNote := newDeckWithNote(t, env, owner.ID)
	secondCard := cardOfNote(t, env, secondNote.ID)
	secondReviewed := submitReviewForUndo(t, router, key, secondCard.PublicID, 0)
	status, raw = doJSON(t, router, http.MethodPost, "/api/v1/reviews/undo", key,
		fmt.Sprintf(`{"card_id":%q,"expected_version":%d}`, secondCard.PublicID, secondReviewed.Version+1))
	if status != http.StatusConflict {
		t.Fatalf("stale undo status = %d, want 409 version_conflict (body %s)", status, raw)
	}
	assertErrorCode(t, raw, CodeVersionConflict)
	var secondReviews int64
	env.db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", secondCard.ID, owner.ID).Count(&secondReviews)
	if secondReviews != 1 {
		t.Errorf("reviews after stale undo = %d, want 1 (no deletion)", secondReviews)
	}
	var secondState store.CardState
	if err := env.db.Where("card_id = ? AND user_id = ?", secondCard.ID, owner.ID).First(&secondState).Error; err != nil {
		t.Fatalf("load second state: %v", err)
	}
	if secondState.Version != secondReviewed.Version {
		t.Errorf("state version after stale undo = %d, want %d", secondState.Version, secondReviewed.Version)
	}
	env.db.Model(&store.AuditLog{}).Where("action = ?", store.ActionReviewUndo).Count(&audits)
	if audits != 1 {
		t.Errorf("audit rows after stale undo = %d, want 1", audits)
	}
}

// TestReviewUndoRESTRejections covers the negative paths of POST /api/v1/reviews/undo: missing scope, another account's
// card, invalid input, unknown card and an omitted expected_version. No rejection may delete a review or write an audit.
func TestReviewUndoRESTRejections(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	owner := seedUser(t, env.db, "undo_reject_owner", store.RoleUser)
	stranger := seedUser(t, env.db, "undo_reject_stranger", store.RoleUser)
	_, note := newDeckWithNote(t, env, owner.ID)
	card := cardOfNote(t, env, note.ID)
	reviewKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeReview}, nil).Plaintext
	router := env.router()
	reviewed := submitReviewForUndo(t, router, reviewKey, card.PublicID, 0)
	validBody := fmt.Sprintf(`{"card_id":%q,"expected_version":%d}`, card.PublicID, reviewed.Version)
	readKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeRead}, nil).Plaintext
	strangerKey := seedKey(t, env.keys, stranger.ID, []string{store.ScopeReview}, nil).Plaintext

	cases := []struct {
		name   string
		key    string
		body   string
		status int
		code   string
	}{
		{"missing review scope", readKey, validBody, http.StatusForbidden, CodeScopeRequired},
		{"another account's card", strangerKey, validBody, http.StatusForbidden, CodeForbidden},
		{"blank card id", reviewKey, `{"card_id":"   ","expected_version":1}`, http.StatusBadRequest, CodeInvalidRequest},
		{"malformed json", reviewKey, `{"card_id":`, http.StatusBadRequest, CodeInvalidRequest},
		{"unknown card", reviewKey, `{"card_id":"01a00000-0000-7000-8000-000000000000","expected_version":0}`, http.StatusNotFound, CodeNotFound},
		{"omitted expected version", reviewKey, fmt.Sprintf(`{"card_id":%q}`, card.PublicID), http.StatusConflict, CodeVersionConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doJSON(t, router, http.MethodPost, "/api/v1/reviews/undo", tc.key, tc.body)
			if status != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", status, tc.status, raw)
			}
			assertErrorCode(t, raw, tc.code)
		})
	}

	var reviews, audits int64
	env.db.Model(&store.Review{}).Where("card_id = ? AND user_id = ?", card.ID, owner.ID).Count(&reviews)
	env.db.Model(&store.AuditLog{}).Where("action = ?", store.ActionReviewUndo).Count(&audits)
	if reviews != 1 || audits != 0 {
		t.Errorf("rejected undos changed data: reviews=%d audits=%d, want 1/0", reviews, audits)
	}
	var state store.CardState
	if err := env.db.Where("card_id = ? AND user_id = ?", card.ID, owner.ID).First(&state).Error; err != nil {
		t.Fatalf("load state: %v", err)
	}
	if state.Version != reviewed.Version {
		t.Errorf("state version after rejected undos = %d, want %d", state.Version, reviewed.Version)
	}
}
