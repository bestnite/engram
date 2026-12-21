package mcp

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.nite07.com/nite/engram/internal/api"
	"git.nite07.com/nite/engram/internal/store"
)

// TestGetReviewHistoryMatchesRESTAndValidates covers the MCP tool boundary: public deck ids resolve to numeric keys,
// the shared service produces the same page as REST, and invalid filter values are tool errors rather than defaults.
func TestGetReviewHistoryMatchesRESTAndValidates(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	u := seedUser(t, db, "history-mcp")
	deck := seedDeck(t, db, u.ID)
	note := &store.Note{DeckID: deck.ID, NoteTypeID: store.Ptr(stockNoteTypeID(t, db, deck.ID, "basic")), TagsJSON: `["mcp"]`}
	if _, err := store.NewNoteStore(db).Create(context.Background(), note, map[string]any{"front": "Q", "back": "A"}); err != nil {
		t.Fatalf("create note: %v", err)
	}
	var card store.Card
	if err := db.Where("note_id = ?", note.ID).First(&card).Error; err != nil {
		t.Fatalf("load card: %v", err)
	}
	day := "2026-12-21"
	at := time.Now().UTC()
	for i, rating := range []int{3, 4} {
		rv := store.Review{
			CardID: card.ID, UserID: u.ID, Rating: rating, GradeSource: "self",
			ReviewedAt: at.Add(time.Duration(i) * time.Minute), ReviewDay: day, StateBefore: 2,
		}
		if err := db.Create(&rv).Error; err != nil {
			t.Fatalf("create review: %v", err)
		}
	}
	key := newKey(t, keys, u.ID, []string{store.ScopeRead})
	cs := connect(t, ts.URL, key)

	args := map[string]any{"day": day, "deck_id": deck.PublicID, "rating": 3, "limit": 50}
	mcpOut, isErr, text := callTool(t, cs, "get_review_history", args)
	if isErr {
		t.Fatalf("get_review_history error: %s", text)
	}
	restPath := fmt.Sprintf("/api/v1/reviews?day=%s&deck=%s&rating=3&limit=50", day, deck.PublicID)
	status, restOut := rest(t, ts.URL, http.MethodGet, restPath, key, "")
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d body %v", restPath, status, restOut)
	}
	if !reflect.DeepEqual(mcpOut, restOut) {
		t.Errorf("get_review_history MCP=%v REST=%v", mcpOut, restOut)
	}

	// No filter returns both rows for this user, newest first.
	mcpAll, isErr, text := callTool(t, cs, "get_review_history", map[string]any{})
	if isErr {
		t.Fatalf("get_review_history(all) error: %s", text)
	}
	all, _ := mcpAll["reviews"].([]any)
	if len(all) != 2 {
		t.Fatalf("get_review_history(all) returned %d reviews, want 2 (%v)", len(all), mcpAll)
	}
	first, _ := all[0].(map[string]any)
	if first["rating"] != float64(4) {
		t.Errorf("newest rating = %v, want 4", first["rating"])
	}

	bad := []struct {
		name string
		args map[string]any
		code string
	}{
		{"rating zero", map[string]any{"rating": 0}, api.CodeInvalidRequest},
		{"rating five", map[string]any{"rating": 5}, api.CodeInvalidRequest},
		{"limit zero", map[string]any{"limit": 0}, api.CodeInvalidRequest},
		{"limit over max", map[string]any{"limit": store.MaxReviewHistoryPageSize + 1}, api.CodeInvalidRequest},
		{"bad cursor", map[string]any{"cursor": "not-a-cursor"}, api.CodeInvalidRequest},
		{"unknown deck", map[string]any{"deck_id": "01920000-0000-7000-8000-000000000000"}, api.CodeNotFound},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, isErr, text := callTool(t, cs, "get_review_history", tc.args)
			if !isErr {
				t.Fatalf("get_review_history(%v) succeeded, want error %s", tc.args, tc.code)
			}
			if !strings.Contains(text, tc.code) {
				t.Errorf("error text = %q, want code %s", text, tc.code)
			}
		})
	}

	// A deck owned by someone else is refused by the shared role check, not returned as empty.
	foreignOwner := seedUser(t, db, "history-mcp-other")
	foreign := seedDeck(t, db, foreignOwner.ID)
	_, isErr, text = callTool(t, cs, "get_review_history", map[string]any{"deck_id": foreign.PublicID})
	if !isErr || !strings.Contains(text, api.CodeForbidden) {
		t.Errorf("foreign deck call isErr=%v text=%q, want %s", isErr, text, api.CodeForbidden)
	}
}
