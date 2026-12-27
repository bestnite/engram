package mcp

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"

	"git.nite07.com/nite/engram/internal/api"
	"git.nite07.com/nite/engram/internal/store"
)

func seedSuspensionNote(t *testing.T, db *gorm.DB, deckID uint64, kind, front string) (store.Note, []store.Card) {
	t.Helper()
	n := store.Note{DeckID: deckID, NoteTypeID: store.Ptr(stockNoteTypeID(t, db, deckID, kind))}
	cards, err := store.NewNoteStore(db).Create(context.Background(), &n, map[string]any{"front": front, "back": "a"})
	if err != nil {
		t.Fatalf("create note %q: %v", front, err)
	}
	if len(cards) == 0 {
		t.Fatalf("create note %q produced no cards", front)
	}
	return n, cards
}

func createMCPKey(t *testing.T, keys *store.APIKeyStore, userID uint64, scopes ...string) *store.CreatedAPIKey {
	t.Helper()
	created, err := keys.Create(context.Background(), store.CreateAPIKeyParams{UserID: userID, Name: "test", Scopes: scopes})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return created
}

func stateSuspended(t *testing.T, db *gorm.DB, cardID, userID uint64) bool {
	t.Helper()
	var n int64
	if err := db.Model(&store.CardState{}).
		Where("card_id = ? AND user_id = ? AND suspended_at IS NOT NULL", cardID, userID).
		Count(&n).Error; err != nil {
		t.Fatalf("count suspended state: %v", err)
	}
	return n > 0
}

func auditExists(t *testing.T, db *gorm.DB, keyID uint64, action string, targetID uint64) bool {
	t.Helper()
	var n int64
	if err := db.Model(&store.AuditLog{}).
		Where("api_key_id = ? AND action = ? AND target_id = ?", keyID, action, targetID).
		Count(&n).Error; err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	return n > 0
}

// TestSuspensionToolsMatchREST covers set_card_suspended and set_note_suspended: the result
// shape matches REST, suspensions are per user on a shared deck, a reader may call both tools,
// both directions write card.suspend/card.unsuspend audit rows with the API key id, unknown
// targets are not_found, and keys without the review scope are refused.
func TestSuspensionToolsMatchREST(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	ctx := context.Background()
	owner := seedUser(t, db, "susp-owner")
	reader := seedUser(t, db, "susp-reader")
	deck := seedDeck(t, db, owner.ID)
	if err := store.NewGrantStore(db).Grant(ctx, deck.ID, reader.ID, store.RoleReader, &owner.ID); err != nil {
		t.Fatalf("grant reader: %v", err)
	}
	_, cards1 := seedSuspensionNote(t, db, deck.ID, "basic", "one")
	card1 := cards1[0]
	note2, cards2 := seedSuspensionNote(t, db, deck.ID, "basic_both", "two")
	sort.Slice(cards2, func(i, j int) bool { return cards2[i].Ordinal < cards2[j].Ordinal })
	if len(cards2) != 2 {
		t.Fatalf("basic_both note produced %d cards, want 2", len(cards2))
	}

	ownerKey := createMCPKey(t, keys, owner.ID, store.ScopeRead, store.ScopeReview)
	readerKey := createMCPKey(t, keys, reader.ID, store.ScopeRead, store.ScopeReview)
	ownerCS := connect(t, ts.URL, ownerKey.Plaintext)
	readerCS := connect(t, ts.URL, readerKey.Plaintext)

	cardResult := func(suspended bool, cardPublicID string) map[string]any {
		return map[string]any{"suspended": suspended, "cards": []any{cardPublicID}}
	}
	noteResult := func(suspended bool) map[string]any {
		return map[string]any{"suspended": suspended, "cards": []any{cards2[0].PublicID, cards2[1].PublicID}}
	}

	// A reader of the shared deck may suspend their own view of one card; the owner is unaffected.
	out, isErr, text := callTool(t, readerCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": true})
	if isErr {
		t.Fatalf("reader set_card_suspended error: %s", text)
	}
	if want := cardResult(true, card1.PublicID); !reflect.DeepEqual(out, want) {
		t.Errorf("reader set_card_suspended = %v, want %v", out, want)
	}
	if !stateSuspended(t, db, card1.ID, reader.ID) {
		t.Error("reader card_states.suspended_at is not set after suspension")
	}
	if stateSuspended(t, db, card1.ID, owner.ID) {
		t.Error("reader suspension leaked to the owner's card_states row")
	}
	if !auditExists(t, db, readerKey.Key.ID, store.ActionCardSuspend, card1.ID) {
		t.Error("reader card.suspend audit row with the access key id is missing")
	}

	// The owner's call returns the same shape as REST PUT /cards/:id/suspension.
	mcpOut, isErr, text := callTool(t, ownerCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": true})
	if isErr {
		t.Fatalf("owner set_card_suspended error: %s", text)
	}
	if want := cardResult(true, card1.PublicID); !reflect.DeepEqual(mcpOut, want) {
		t.Errorf("owner set_card_suspended = %v, want %v", mcpOut, want)
	}
	status, restOut := rest(t, ts.URL, http.MethodPut, "/api/v1/cards/"+card1.PublicID+"/suspension", ownerKey.Plaintext, "")
	if status != http.StatusOK || !reflect.DeepEqual(mcpOut, restOut) {
		t.Errorf("REST PUT card suspension = %d %v, want 200 %v", status, restOut, mcpOut)
	}

	// Unsuspending the owner's card clears only the owner's row; the reader's suspension stays.
	mcpOut, isErr, text = callTool(t, ownerCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": false})
	if isErr {
		t.Fatalf("owner set_card_suspended(false) error: %s", text)
	}
	if want := cardResult(false, card1.PublicID); !reflect.DeepEqual(mcpOut, want) {
		t.Errorf("owner set_card_suspended(false) = %v, want %v", mcpOut, want)
	}
	if stateSuspended(t, db, card1.ID, owner.ID) {
		t.Error("owner card_states.suspended_at is still set after unsuspension")
	}
	if !stateSuspended(t, db, card1.ID, reader.ID) {
		t.Error("owner unsuspension cleared the reader's suspension")
	}
	if !auditExists(t, db, ownerKey.Key.ID, store.ActionCardUnsuspend, card1.ID) {
		t.Error("owner card.unsuspend audit row with the access key id is missing")
	}
	if _, isErr, text = callTool(t, readerCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": false}); isErr {
		t.Fatalf("reader set_card_suspended(false) error: %s", text)
	}
	if stateSuspended(t, db, card1.ID, reader.ID) {
		t.Error("reader card_states.suspended_at is still set after unsuspension")
	}
	if !auditExists(t, db, readerKey.Key.ID, store.ActionCardUnsuspend, card1.ID) {
		t.Error("reader card.unsuspend audit row with the access key id is missing")
	}

	// The owner suspends every card under note2 through MCP, matching REST PUT /notes/:id/suspension.
	mcpNoteOut, isErr, text := callTool(t, ownerCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": true})
	if isErr {
		t.Fatalf("owner set_note_suspended error: %s", text)
	}
	if want := noteResult(true); !reflect.DeepEqual(mcpNoteOut, want) {
		t.Errorf("owner set_note_suspended = %v, want %v", mcpNoteOut, want)
	}
	status, restNoteOut := rest(t, ts.URL, http.MethodPut, "/api/v1/notes/"+note2.PublicID+"/suspension", ownerKey.Plaintext, "")
	if status != http.StatusOK || !reflect.DeepEqual(mcpNoteOut, restNoteOut) {
		t.Errorf("REST PUT note suspension = %d %v, want 200 %v", status, restNoteOut, mcpNoteOut)
	}
	for _, c := range cards2 {
		if !stateSuspended(t, db, c.ID, owner.ID) {
			t.Errorf("owner card state for card %s not suspended by set_note_suspended", c.PublicID)
		}
		if stateSuspended(t, db, c.ID, reader.ID) {
			t.Errorf("owner note suspension leaked to reader on card %s", c.PublicID)
		}
	}

	// A shared-deck reader may also suspend and unsuspend all their cards under a note.
	if out, isErr, text = callTool(t, readerCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": true}); isErr {
		t.Fatalf("reader set_note_suspended error: %s", text)
	} else if want := noteResult(true); !reflect.DeepEqual(out, want) {
		t.Errorf("reader set_note_suspended = %v, want %v", out, want)
	}
	for _, c := range cards2 {
		if !stateSuspended(t, db, c.ID, reader.ID) {
			t.Errorf("reader card state for card %s not suspended by set_note_suspended", c.PublicID)
		}
		if !auditExists(t, db, readerKey.Key.ID, store.ActionCardSuspend, c.ID) {
			t.Errorf("reader card.suspend audit row missing for card %d", c.ID)
		}
	}
	if _, isErr, text = callTool(t, readerCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": false}); isErr {
		t.Fatalf("reader set_note_suspended(false) error: %s", text)
	}
	for _, c := range cards2 {
		if stateSuspended(t, db, c.ID, reader.ID) {
			t.Errorf("reader card state for card %s still suspended after set_note_suspended(false)", c.PublicID)
		}
		if !stateSuspended(t, db, c.ID, owner.ID) {
			t.Errorf("reader unsuspension cleared owner's suspension on card %s", c.PublicID)
		}
		if !auditExists(t, db, readerKey.Key.ID, store.ActionCardUnsuspend, c.ID) {
			t.Errorf("reader card.unsuspend audit row missing for card %d", c.ID)
		}
	}
	if _, isErr, text = callTool(t, ownerCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": false}); isErr {
		t.Fatalf("owner set_note_suspended(false) error: %s", text)
	}
	for _, c := range cards2 {
		if stateSuspended(t, db, c.ID, owner.ID) {
			t.Errorf("owner card state for card %s still suspended after set_note_suspended(false)", c.PublicID)
		}
		if !auditExists(t, db, ownerKey.Key.ID, store.ActionCardUnsuspend, c.ID) {
			t.Errorf("owner card.unsuspend audit row missing for card %d", c.ID)
		}
	}

	// Unknown card and note ids are tool errors carrying the shared not_found code.
	unknownCard, isErr, text := callTool(t, ownerCS, "set_card_suspended", map[string]any{
		"card_id": "01a00000-0000-7000-8000-000000000000", "suspended": true,
	})
	if !isErr || unknownCard != nil || !strings.Contains(text, api.CodeNotFound) {
		t.Errorf("unknown card = %v isErr=%v text=%q, want not_found tool error", unknownCard, isErr, text)
	}
	unknownNote, isErr, text := callTool(t, ownerCS, "set_note_suspended", map[string]any{
		"note_id": "01a00000-0000-7000-8000-000000000000", "suspended": true,
	})
	if !isErr || unknownNote != nil || !strings.Contains(text, api.CodeNotFound) {
		t.Errorf("unknown note = %v isErr=%v text=%q, want not_found tool error", unknownNote, isErr, text)
	}

	// A read-only or read+write key without the review scope is refused on both tools.
	readCS := connect(t, ts.URL, createMCPKey(t, keys, owner.ID, store.ScopeRead).Plaintext)
	writeCS := connect(t, ts.URL, createMCPKey(t, keys, owner.ID, store.ScopeRead, store.ScopeWrite).Plaintext)
	for _, tc := range []struct {
		name string
		cs   *sdkmcp.ClientSession
		tool string
		args map[string]any
	}{
		{"read key card", readCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": true}},
		{"read key note", readCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": true}},
		{"write key card", writeCS, "set_card_suspended", map[string]any{"card_id": card1.PublicID, "suspended": true}},
		{"write key note", writeCS, "set_note_suspended", map[string]any{"note_id": note2.PublicID, "suspended": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, isErr, text := callTool(t, tc.cs, tc.tool, tc.args)
			if !isErr || !strings.Contains(text, api.CodeScopeRequired) {
				t.Errorf("%s isErr=%v text=%q, want scope_required", tc.tool, isErr, text)
			}
		})
	}

	// The new tools declare string ids and a required boolean suspended flag.
	for _, tc := range []struct{ tool, idField string }{
		{"set_card_suspended", "card_id"},
		{"set_note_suspended", "note_id"},
	} {
		tool := findTool(t, ownerCS, tc.tool)
		if !schemaHasType(propType(t, tool, tc.idField), "string") {
			t.Errorf("%s.%s schema is not a string", tc.tool, tc.idField)
		}
		if !schemaHasType(propType(t, tool, "suspended"), "boolean") {
			t.Errorf("%s.suspended schema is not a boolean", tc.tool)
		}
	}
}

// TestSearchNotesSuspendedMatchesRESTAndSchema covers status=suspended over MCP and REST:
// each caller's listing matches the same query over REST, an unknown status is refused, and
// the search_notes schema names every accepted status.
func TestSearchNotesSuspendedMatchesRESTAndSchema(t *testing.T) {
	_, db, keys, ts := newEnv(t)
	ctx := context.Background()
	owner := seedUser(t, db, "search-susp-owner")
	reader := seedUser(t, db, "search-susp-reader")
	deck := seedDeck(t, db, owner.ID)
	if err := store.NewGrantStore(db).Grant(ctx, deck.ID, reader.ID, store.RoleReader, &owner.ID); err != nil {
		t.Fatalf("grant reader: %v", err)
	}
	note1, cards1 := seedSuspensionNote(t, db, deck.ID, "basic", "one")
	note2, cards2 := seedSuspensionNote(t, db, deck.ID, "basic", "two")
	_, cards3 := seedSuspensionNote(t, db, deck.ID, "basic", "three")
	if cards3[0].ID == 0 {
		t.Fatal("created card has zero id")
	}

	ownerKey := createMCPKey(t, keys, owner.ID, store.ScopeRead, store.ScopeReview)
	readerKey := createMCPKey(t, keys, reader.ID, store.ScopeRead, store.ScopeReview)
	ownerCS := connect(t, ts.URL, ownerKey.Plaintext)
	readerCS := connect(t, ts.URL, readerKey.Plaintext)

	// Each user suspends a different card, so each sees one suspended note of their own.
	if _, isErr, text := callTool(t, ownerCS, "set_card_suspended", map[string]any{"card_id": cards2[0].PublicID, "suspended": true}); isErr {
		t.Fatalf("owner set_card_suspended error: %s", text)
	}
	if _, isErr, text := callTool(t, readerCS, "set_card_suspended", map[string]any{"card_id": cards1[0].PublicID, "suspended": true}); isErr {
		t.Fatalf("reader set_card_suspended error: %s", text)
	}

	cases := []struct {
		name     string
		cs       *sdkmcp.ClientSession
		key      string
		wantNote string
	}{
		{"owner", ownerCS, ownerKey.Plaintext, note2.PublicID},
		{"reader", readerCS, readerKey.Plaintext, note1.PublicID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mcpOut, isErr, text := callTool(t, tc.cs, "search_notes", map[string]any{
				"deck_id": deck.PublicID, "status": "suspended", "page": 1, "per_page": 50,
			})
			if isErr {
				t.Fatalf("search_notes error: %s", text)
			}
			status, restOut := rest(t, ts.URL, http.MethodGet,
				"/api/v1/decks/"+deck.PublicID+"/notes?status=suspended&page=1&per_page=50", tc.key, "")
			if status != http.StatusOK {
				t.Fatalf("REST notes status=%d body=%v", status, restOut)
			}
			if !reflect.DeepEqual(mcpOut, restOut) {
				t.Errorf("search_notes status=suspended MCP=%v REST=%v", mcpOut, restOut)
			}
			notes, _ := restOut["notes"].([]any)
			if restOut["total"] != float64(1) || len(notes) != 1 {
				t.Fatalf("suspended listing = total %v notes %v, want one note", restOut["total"], notes)
			}
			got := notes[0].(map[string]any)
			if got["id"] != tc.wantNote {
				t.Errorf("suspended note id = %v, want %s", got["id"], tc.wantNote)
			}
		})
	}

	// An unknown status is refused by both transports instead of being treated as active.
	_, isErr, text := callTool(t, ownerCS, "search_notes", map[string]any{"deck_id": deck.PublicID, "status": "bogus"})
	if !isErr || !strings.Contains(text, api.CodeInvalidRequest) {
		t.Errorf("unknown status over MCP isErr=%v text=%q, want invalid_request", isErr, text)
	}
	status, restErr := rest(t, ts.URL, http.MethodGet, "/api/v1/decks/"+deck.PublicID+"/notes?status=bogus", ownerKey.Plaintext, "")
	if status != http.StatusBadRequest || errorCode(restErr) != api.CodeInvalidRequest {
		t.Errorf("unknown status over REST = %d %v, want 400 invalid_request", status, restErr)
	}

	// The schema names every accepted value and marks active as the default.
	tool := findTool(t, ownerCS, "search_notes")
	statusSchema := propType(t, tool, "status")
	description, _ := statusSchema["description"].(string)
	for _, value := range []string{"active", "deleted", "all", "suspended"} {
		if !strings.Contains(description, value) {
			t.Errorf("search_notes.status schema description = %q, missing %q", description, value)
		}
	}
	if !strings.Contains(description, "default") {
		t.Errorf("search_notes.status schema description = %q, want the default named", description)
	}
}
