package store

import (
	"context"
	"testing"
	"time"
)

// TestNoteListSuspendedStatusIsPerViewer covers the suspended status filter: a live note matches
// only for a viewer with a suspended undeleted card under it, and active, deleted and all keep
// their existing scope.
func TestNoteListSuspendedStatusIsPerViewer(t *testing.T) {
	for driver, db := range testDatabases(t) {
		t.Run(driver, func(t *testing.T) {
			if err := db.AutoMigrate(AllModels()...); err != nil {
				t.Fatalf("AutoMigrate() error = %v", err)
			}
			ctx := context.Background()
			users := seedUsers(t, db, "note_status_owner", "note_status_reader", "note_status_other")
			owner, reader, other := users[0], users[1], users[2]
			deckID := seedDeck(t, db, owner)
			if err := NewGrantStore(db).Grant(ctx, deckID, reader, RoleReader, &owner); err != nil {
				t.Fatalf("Grant() error = %v", err)
			}
			notes := NewNoteStore(db)

			createNote := func(front string) (Note, Card) {
				t.Helper()
				n := noteOfKind(t, db, deckID, "basic")
				cards, err := notes.Create(ctx, n, map[string]any{"front": front, "back": "a"})
				if err != nil {
					t.Fatalf("Create(%s) error = %v", front, err)
				}
				if len(cards) != 1 {
					t.Fatalf("Create(%s) made %d cards, want 1", front, len(cards))
				}
				return *n, cards[0]
			}
			suspend := func(card Card, userID uint64) {
				t.Helper()
				at := time.Now().UTC()
				if err := db.Create(&CardState{CardID: card.ID, UserID: userID, State: "new", SuspendedAt: &at}).Error; err != nil {
					t.Fatalf("create suspended card state: %v", err)
				}
			}

			noteOwner, cardOwner := createNote("owner-suspended")
			suspend(cardOwner, owner)

			noteReader, cardReader := createNote("reader-suspended")
			suspend(cardReader, reader)

			notePlain, cardPlain := createNote("not-suspended")
			if cardPlain.ID == 0 {
				t.Fatal("created card has zero id")
			}

			noteDeleted, cardDeleted := createNote("deleted-note")
			suspend(cardDeleted, owner)
			if err := notes.Delete(ctx, noteDeleted.ID); err != nil {
				t.Fatalf("Delete(noteDeleted) error = %v", err)
			}

			noteDeletedCard, cardDeletedCard := createNote("deleted-card")
			suspend(cardDeletedCard, owner)
			if err := db.Delete(&Card{}, cardDeletedCard.ID).Error; err != nil {
				t.Fatalf("soft delete card: %v", err)
			}

			list := func(opts NoteListOptions) ([]Note, int64) {
				t.Helper()
				opts.DeckID = deckID
				got, total, err := notes.List(ctx, opts)
				if err != nil {
					t.Fatalf("List(%+v) error = %v", opts, err)
				}
				return got, total
			}
			ids := func(list []Note) map[uint64]bool {
				out := make(map[uint64]bool, len(list))
				for _, n := range list {
					out[n.ID] = true
				}
				return out
			}

			// Each viewer sees only the note they suspended; the other user's suspension does not count.
			got, total := list(NoteListOptions{Status: NoteStatusSuspended, ViewerUserID: owner})
			if total != 1 || len(got) != 1 || got[0].ID != noteOwner.ID {
				t.Errorf("owner suspended = total %d ids %v, want only note %d", total, ids(got), noteOwner.ID)
			}
			got, total = list(NoteListOptions{Status: NoteStatusSuspended, ViewerUserID: reader})
			if total != 1 || len(got) != 1 || got[0].ID != noteReader.ID {
				t.Errorf("reader suspended = total %d ids %v, want only note %d", total, ids(got), noteReader.ID)
			}

			// A viewer with no suspended card matches nothing, including when the viewer id is absent.
			for _, viewer := range []uint64{other, 0} {
				if got, total := list(NoteListOptions{Status: NoteStatusSuspended, ViewerUserID: viewer}); total != 0 || len(got) != 0 {
					t.Errorf("viewer %d suspended = total %d ids %v, want empty", viewer, total, ids(got))
				}
			}

			// The existing statuses keep their scope and are unaffected by suspensions.
			got, total = list(NoteListOptions{Status: NoteStatusActive, ViewerUserID: owner})
			if total != 4 || len(got) != 4 {
				t.Errorf("active = total %d len %d, want 4", total, len(got))
			}
			if ids(got)[noteDeleted.ID] || !ids(got)[noteOwner.ID] || !ids(got)[noteReader.ID] ||
				!ids(got)[notePlain.ID] || !ids(got)[noteDeletedCard.ID] {
				t.Errorf("active ids = %v, want all live notes", ids(got))
			}
			if got, total := list(NoteListOptions{ViewerUserID: owner}); total != 4 || len(got) != 4 {
				t.Errorf("empty status = total %d len %d, want active's 4", total, len(got))
			}
			got, total = list(NoteListOptions{Status: NoteStatusDeleted, ViewerUserID: owner})
			if total != 1 || len(got) != 1 || got[0].ID != noteDeleted.ID {
				t.Errorf("deleted = total %d ids %v, want only note %d", total, ids(got), noteDeleted.ID)
			}
			got, total = list(NoteListOptions{Status: NoteStatusAll, ViewerUserID: owner})
			if total != 5 || len(got) != 5 {
				t.Errorf("all = total %d len %d, want 5", total, len(got))
			}
		})
	}
}
