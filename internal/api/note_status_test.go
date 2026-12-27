package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"git.nite07.com/nite/engram/internal/store"
)

// TestNoteListStatusOverREST covers the note status filter over REST: suspended returns only
// the caller's live notes with a suspended undeleted card, other users' suspensions stay
// invisible, unknown statuses are rejected, and active/deleted/all keep their existing results.
func TestNoteListStatusOverREST(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	ctx := context.Background()
	owner := seedUser(t, env.db, "note-status-owner", store.RoleUser)
	reader := seedUser(t, env.db, "note-status-reader", store.RoleUser)
	member := seedUser(t, env.db, "note-status-member", store.RoleUser)
	deck := seedDeck(t, env.db, owner.ID)
	for _, u := range []*store.User{reader, member} {
		if err := store.NewGrantStore(env.db).Grant(ctx, deck.ID, u.ID, store.RoleReader, &owner.ID); err != nil {
			t.Fatalf("Grant(%s) error = %v", u.Username, err)
		}
	}
	type seededNote struct {
		note store.Note
		card store.Card
	}
	seed := func(front string) seededNote {
		t.Helper()
		card := seedKindCard(t, env.db, deck.ID, "basic", fmt.Sprintf(`{"front":%q,"back":"a"}`, front), "forward")
		var note store.Note
		if err := env.db.First(&note, card.NoteID).Error; err != nil {
			t.Fatalf("load note of card: %v", err)
		}
		return seededNote{note: note, card: card}
	}
	n1 := seed("one")
	n2 := seed("two")
	n3 := seed("three")
	n4 := seed("four")

	ownerKey := seedKey(t, env.keys, owner.ID, []string{store.ScopeRead, store.ScopeWrite, store.ScopeReview}, nil)
	readerKey := seedKey(t, env.keys, reader.ID, []string{store.ScopeRead, store.ScopeReview}, nil)
	memberKey := seedKey(t, env.keys, member.ID, []string{store.ScopeRead}, nil)
	router := env.router()

	suspendCard := func(cardPublicID, key string) {
		t.Helper()
		if status, raw := doJSON(t, router, http.MethodPut, "/api/v1/cards/"+cardPublicID+"/suspension", key, ""); status != http.StatusOK {
			t.Fatalf("PUT card suspension = %d (%s)", status, raw)
		}
	}
	suspendCard(n1.card.PublicID, ownerKey.Plaintext)
	suspendCard(n4.card.PublicID, ownerKey.Plaintext)
	suspendCard(n2.card.PublicID, readerKey.Plaintext)

	// Delete n4 while it is suspended by the owner: a deleted note must not match status=suspended.
	if status, raw := doJSON(t, router, http.MethodDelete, "/api/v1/notes/"+n4.note.PublicID, ownerKey.Plaintext, ""); status != http.StatusOK {
		t.Fatalf("DELETE note = %d (%s)", status, raw)
	}

	type notesBody struct {
		Notes []map[string]any `json:"notes"`
		Total int64            `json:"total"`
	}
	list := func(key, status string) notesBody {
		t.Helper()
		path := "/api/v1/decks/" + deck.PublicID + "/notes"
		if status != "" {
			path += "?status=" + status
		}
		statusCode, raw := doJSON(t, router, http.MethodGet, path, key, "")
		if statusCode != http.StatusOK {
			t.Fatalf("GET %s = %d (%s)", path, statusCode, raw)
		}
		var body notesBody
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode %s: %v (%s)", path, err, raw)
		}
		return body
	}
	ids := func(body notesBody) map[string]bool {
		out := make(map[string]bool, len(body.Notes))
		for _, n := range body.Notes {
			out[n["id"].(string)] = true
		}
		return out
	}

	ownerSuspended := list(ownerKey.Plaintext, "suspended")
	if ownerSuspended.Total != 1 || len(ownerSuspended.Notes) != 1 || ownerSuspended.Notes[0]["id"] != n1.note.PublicID {
		t.Errorf("owner suspended = %v, want only note %s", ownerSuspended, n1.note.PublicID)
	}
	if ownerSuspended.Notes[0]["suspended"] != true {
		t.Errorf("owner suspended note field = %v, want true", ownerSuspended.Notes[0]["suspended"])
	}
	readerSuspended := list(readerKey.Plaintext, "suspended")
	if readerSuspended.Total != 1 || len(readerSuspended.Notes) != 1 || readerSuspended.Notes[0]["id"] != n2.note.PublicID {
		t.Errorf("reader suspended = %v, want only note %s", readerSuspended, n2.note.PublicID)
	}
	memberSuspended := list(memberKey.Plaintext, "suspended")
	if memberSuspended.Total != 0 || len(memberSuspended.Notes) != 0 {
		t.Errorf("member suspended = %v, want empty", memberSuspended)
	}

	if body := list(ownerKey.Plaintext, "active"); body.Total != 3 || len(ids(body)) != 3 ||
		!ids(body)[n1.note.PublicID] || !ids(body)[n2.note.PublicID] || !ids(body)[n3.note.PublicID] {
		t.Errorf("active = %v, want the three live notes", body)
	}
	if body := list(ownerKey.Plaintext, "deleted"); body.Total != 1 || len(body.Notes) != 1 || body.Notes[0]["id"] != n4.note.PublicID {
		t.Errorf("deleted = %v, want only note %s", body, n4.note.PublicID)
	}
	if body := list(ownerKey.Plaintext, "all"); body.Total != 4 || len(body.Notes) != 4 {
		t.Errorf("all = %v, want four notes", body)
	}

	statusCode, raw := doJSON(t, router, http.MethodGet, "/api/v1/decks/"+deck.PublicID+"/notes?status=bogus", ownerKey.Plaintext, "")
	if statusCode != http.StatusBadRequest {
		t.Fatalf("GET unknown status = %d, want 400 (%s)", statusCode, raw)
	}
	assertErrorCode(t, raw, CodeInvalidRequest)
}
