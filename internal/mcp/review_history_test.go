package mcp

import (
	"testing"
	"time"

	"git.nite07.com/nite/engram/internal/store"
)

// TestReviewHistoryTool: get_review_history shares the service method with REST GET /reviews.
func TestReviewHistoryTool(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	u := seedUser(t, db, "history-mcp")
	deck := seedDeck(t, db, u.ID)
	seedDueCardMCP(t, db, deck.ID)
	cs := connect(t, ts.URL, newKey(t, keys, u.ID, []string{store.ScopeRead}))

	var card store.Card
	if err := db.Joins("JOIN notes ON notes.id = cards.note_id").Where("notes.deck_id = ?", deck.ID).First(&card).Error; err != nil {
		t.Fatalf("load card: %v", err)
	}
	if err := db.Create(&store.Review{CardID: card.ID, UserID: u.ID, Rating: 3, GradeSource: "self", ReviewedAt: time.Now().UTC(), ReviewDay: "2026-10-31"}).Error; err != nil {
		t.Fatalf("create review: %v", err)
	}

	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantErr bool
	}{
		{name: "one day", args: map[string]any{"day": "2026-10-31", "deck_id": deck.PublicID, "new_only": true}},
		{name: "malformed day", args: map[string]any{"day": "yesterday"}, wantErr: true},
		{name: "unknown deck", args: map[string]any{"deck_id": "01a00000-0000-7000-8000-000000000000"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, isErr, text := callTool(t, cs, "get_review_history", tc.args)
			if isErr != tc.wantErr {
				t.Fatalf("get_review_history isErr = %v (%s), want %v", isErr, text, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if rows, _ := out["reviews"].([]any); len(rows) != 1 {
				t.Errorf("get_review_history = %v, want one review", out)
			}
		})
	}
}
