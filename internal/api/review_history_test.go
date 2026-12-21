package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.nite07.com/nite/engram/internal/reviewday"
	"git.nite07.com/nite/engram/internal/store"
)

// seedHistoryNote creates one basic note (and its card) in deck and returns the persisted rows.
func seedHistoryNote(t *testing.T, env *testEnv, deck *store.Deck, ownerID uint64, front, back string, tags []string) (*store.Note, *store.Card) {
	t.Helper()
	tagsJSON := "[]"
	if len(tags) > 0 {
		raw, err := json.Marshal(tags)
		if err != nil {
			t.Fatalf("encode tags: %v", err)
		}
		tagsJSON = string(raw)
	}
	note := &store.Note{
		DeckID: deck.ID, NoteTypeID: store.Ptr(stockNoteTypeID(t, env.db, deck.ID, "basic")),
		TagsJSON: tagsJSON, CreatedBy: store.Ptr(ownerID),
	}
	if _, err := store.NewNoteStore(env.db).Create(context.Background(), note, map[string]any{"front": front, "back": back}); err != nil {
		t.Fatalf("create note: %v", err)
	}
	var stored store.Note
	if err := env.db.First(&stored, note.ID).Error; err != nil {
		t.Fatalf("reload note: %v", err)
	}
	var card store.Card
	if err := env.db.Where("note_id = ?", note.ID).First(&card).Error; err != nil {
		t.Fatalf("load card: %v", err)
	}
	return &stored, &card
}

// seedHistoryReview inserts a review row directly; history tests do not need to drive the scheduler.
func seedHistoryReview(t *testing.T, env *testEnv, cardID, userID uint64, at time.Time, day string, rating int) *store.Review {
	t.Helper()
	rv := &store.Review{
		CardID: cardID, UserID: userID, Rating: rating, GradeSource: "self",
		ReviewedAt: at, ReviewDay: day, StateBefore: 2,
	}
	if err := env.db.Create(rv).Error; err != nil {
		t.Fatalf("create review: %v", err)
	}
	return rv
}

func getReviewHistory(t *testing.T, env *testEnv, key, query string) (int, ReviewHistoryPage, []byte) {
	t.Helper()
	status, raw := doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews"+query, key, "")
	if status != http.StatusOK {
		return status, ReviewHistoryPage{}, raw
	}
	var page ReviewHistoryPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode review history: %v (body %s)", err, raw)
	}
	return status, page, raw
}

func reviewHistoryIDs(page ReviewHistoryPage) []string {
	out := make([]string, 0, len(page.Reviews))
	for _, item := range page.Reviews {
		out = append(out, item.ID)
	}
	return out
}

// TestReviewHistoryRESTFiltersAndContent is the positive contract: newest first, filters combine with AND,
// another user's rows never appear, and each item carries the reviewed card's live content and order.
func TestReviewHistoryRESTFiltersAndContent(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	alice := seedUser(t, env.db, "history_alice", store.RoleUser)
	bob := seedUser(t, env.db, "history_bob", store.RoleUser)
	deck1 := seedDeck(t, env.db, alice.ID)
	deck2 := seedDeck(t, env.db, alice.ID)
	note1, card1 := seedHistoryNote(t, env, deck1, alice.ID, "Q1", "A1", []string{"vocab", "gre"})
	_, card2 := seedHistoryNote(t, env, deck1, alice.ID, "Q2", "A2", nil)
	_, card3 := seedHistoryNote(t, env, deck2, alice.ID, "Q3", "A3", nil)

	today := reviewday.Day(env.now, time.UTC, 4)
	yesterday := reviewday.Shift(today, -1)
	r1 := seedHistoryReview(t, env, card1.ID, alice.ID, env.now.Add(-30*time.Minute), today, 3)
	r2 := seedHistoryReview(t, env, card2.ID, alice.ID, env.now.Add(-20*time.Minute), today, 1)
	r3 := seedHistoryReview(t, env, card1.ID, alice.ID, env.now.Add(-10*time.Minute), today, 3)
	r4 := seedHistoryReview(t, env, card3.ID, alice.ID, env.now.Add(-5*time.Minute), today, 4)
	r5 := seedHistoryReview(t, env, card1.ID, alice.ID, env.now.Add(-24*time.Hour), yesterday, 2)
	seedHistoryReview(t, env, card1.ID, bob.ID, env.now, today, 3)

	key := seedKey(t, env.keys, alice.ID, []string{store.ScopeRead}, nil).Plaintext

	status, all, raw := getReviewHistory(t, env, key, "")
	if status != http.StatusOK {
		t.Fatalf("GET /reviews status = %d body %s", status, raw)
	}
	wantAll := []string{r4.PublicID, r3.PublicID, r2.PublicID, r1.PublicID, r5.PublicID}
	if got := reviewHistoryIDs(all); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("unfiltered ids = %v, want %v", got, wantAll)
	}
	if all.NextCursor != "" {
		t.Errorf("unfiltered next_cursor = %q, want empty", all.NextCursor)
	}

	status, todayPage, raw := getReviewHistory(t, env, key, "?day=today")
	if status != http.StatusOK {
		t.Fatalf("GET /reviews?day=today status = %d body %s", status, raw)
	}
	if got, want := reviewHistoryIDs(todayPage), []string{r4.PublicID, r3.PublicID, r2.PublicID, r1.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("today ids = %v, want %v", got, want)
	}

	_, yesterdayPage, raw := getReviewHistory(t, env, key, "?day="+yesterday)
	if len(yesterdayPage.Reviews) != 1 || yesterdayPage.Reviews[0].ID != r5.PublicID {
		t.Fatalf("yesterday page = %+v (body %s), want only %s", yesterdayPage, raw, r5.PublicID)
	}

	_, deckPage, raw := getReviewHistory(t, env, key, "?deck="+deck1.PublicID)
	if got, want := reviewHistoryIDs(deckPage), []string{r3.PublicID, r2.PublicID, r1.PublicID, r5.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("deck ids = %v, want %v (body %s)", got, want, raw)
	}

	_, ratingPage, raw := getReviewHistory(t, env, key, "?rating=3")
	if got, want := reviewHistoryIDs(ratingPage), []string{r3.PublicID, r1.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("rating=3 ids = %v, want %v (body %s)", got, want, raw)
	}

	_, combined, raw := getReviewHistory(t, env, key,
		fmt.Sprintf("?day=%s&deck=%s&rating=3", today, deck1.PublicID))
	if got, want := reviewHistoryIDs(combined), []string{r3.PublicID, r1.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("combined ids = %v, want %v (body %s)", got, want, raw)
	}

	item := combined.Reviews[0]
	if item.CardID != card1.PublicID || item.NoteID != note1.PublicID || item.DeckID != deck1.PublicID {
		t.Errorf("item identities = card %q note %q deck %q, want %q/%q/%q",
			item.CardID, item.NoteID, item.DeckID, card1.PublicID, note1.PublicID, deck1.PublicID)
	}
	wantFields := store.NoteFieldValues(note1.FieldsJSON)
	if !reflect.DeepEqual(item.Fields, wantFields) {
		t.Errorf("item fields = %v, want %v", item.Fields, wantFields)
	}
	if !reflect.DeepEqual(item.Tags, []string{"vocab", "gre"}) {
		t.Errorf("item tags = %v, want [vocab gre]", item.Tags)
	}
	if !reflect.DeepEqual(item.FieldOrder, []string{"front", "back"}) {
		t.Errorf("item field_order = %v, want [front back]", item.FieldOrder)
	}
	if item.Template == "" {
		t.Errorf("item template is empty")
	}
	if item.Rating != 3 || item.StateBefore != 2 || item.GradeSource != "self" || item.ReviewDay != today {
		t.Errorf("item review metadata = %+v, want rating 3 state 2 source self day %s", item, today)
	}
	if !item.ReviewedAt.Equal(env.now.Add(-10 * time.Minute)) {
		t.Errorf("item reviewed_at = %s, want %s", item.ReviewedAt, env.now.Add(-10*time.Minute))
	}
}

// TestReviewHistoryValidation covers the negative branches: filters are strict and malformed pagination never
// silently falls back to a default, on the REST surface.
func TestReviewHistoryValidation(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	user := seedUser(t, env.db, "history_invalid", store.RoleUser)
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeRead}, nil).Plaintext
	cases := []struct {
		name   string
		query  string
		status int
		code   string
	}{
		{"non-padded day", "?day=2026-1-2", http.StatusBadRequest, CodeInvalidRequest},
		{"invalid day", "?day=not-a-day", http.StatusBadRequest, CodeInvalidRequest},
		{"rating zero", "?rating=0", http.StatusBadRequest, CodeInvalidRequest},
		{"rating five", "?rating=5", http.StatusBadRequest, CodeInvalidRequest},
		{"rating text", "?rating=x", http.StatusBadRequest, CodeInvalidRequest},
		{"limit zero", "?limit=0", http.StatusBadRequest, CodeInvalidRequest},
		{"limit over max", fmt.Sprintf("?limit=%d", store.MaxReviewHistoryPageSize+1), http.StatusBadRequest, CodeInvalidRequest},
		{"limit text", "?limit=x", http.StatusBadRequest, CodeInvalidRequest},
		{"invalid cursor", "?cursor=not-a-cursor", http.StatusBadRequest, CodeInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews"+tc.query, key, "")
			if status != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", status, tc.status, raw)
			}
			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error.Code != tc.code {
				t.Errorf("error code = %q (err %v, body %s), want %q", envelope.Error.Code, err, raw, tc.code)
			}
		})
	}
}

// TestReviewHistoryPagination asserts the keyset contract: equal timestamps have a stable total order, pages do
// not duplicate or skip rows, and a review inserted after page 1 does not shift page 2.
func TestReviewHistoryPagination(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	user := seedUser(t, env.db, "history_page", store.RoleUser)
	deck := seedDeck(t, env.db, user.ID)
	_, card := seedHistoryNote(t, env, deck, user.ID, "Q", "A", nil)
	day := reviewday.Day(env.now, time.UTC, 4)
	at := env.now.Add(-time.Hour)
	reviews := make([]*store.Review, 0, 5)
	for i := 0; i < 5; i++ {
		reviews = append(reviews, seedHistoryReview(t, env, card.ID, user.ID, at, day, 3))
	}
	key := seedKey(t, env.keys, user.ID, []string{store.ScopeRead}, nil).Plaintext

	_, page1, raw := getReviewHistory(t, env, key, "?limit=2")
	want1 := []string{reviews[4].PublicID, reviews[3].PublicID}
	if got := reviewHistoryIDs(page1); !reflect.DeepEqual(got, want1) {
		t.Fatalf("page 1 ids = %v, want %v (body %s)", got, want1, raw)
	}
	if page1.NextCursor == "" {
		t.Fatalf("page 1 next_cursor is empty")
	}

	// A review inserted after the first page has a newer timestamp, so it sorts before the cursor and must not
	// appear on later pages; the cursor still points at the original boundary.
	inserted := seedHistoryReview(t, env, card.ID, user.ID, env.now, day, 4)

	_, page2, raw := getReviewHistory(t, env, key, "?limit=2&cursor="+page1.NextCursor)
	want2 := []string{reviews[2].PublicID, reviews[1].PublicID}
	if got := reviewHistoryIDs(page2); !reflect.DeepEqual(got, want2) {
		t.Fatalf("page 2 ids = %v, want %v (body %s)", got, want2, raw)
	}
	if page2.NextCursor == "" {
		t.Fatalf("page 2 next_cursor is empty")
	}
	_, page3, raw := getReviewHistory(t, env, key, "?limit=2&cursor="+page2.NextCursor)
	want3 := []string{reviews[0].PublicID}
	if got := reviewHistoryIDs(page3); !reflect.DeepEqual(got, want3) {
		t.Fatalf("page 3 ids = %v, want %v (body %s)", got, want3, raw)
	}
	if page3.NextCursor != "" {
		t.Fatalf("page 3 next_cursor = %q, want empty", page3.NextCursor)
	}
	for _, page := range []ReviewHistoryPage{page1, page2, page3} {
		for _, item := range page.Reviews {
			if item.ID == inserted.PublicID {
				t.Errorf("inserted review %s appeared after the first page", inserted.PublicID)
			}
		}
	}
}

// TestReviewHistoryVisibilityAndOwnership is the privacy contract: only the caller's rows, only live cards in
// decks the caller can currently read. Revoking a grant, soft-deleting a note and hard-deleting a deck all remove
// the content from history while the review rows (and get_stats counts) remain in the database.
func TestReviewHistoryVisibilityAndOwnership(t *testing.T) {
	env := newTestEnv(t, 600, 600)
	owner := seedUser(t, env.db, "history_owner", store.RoleUser)
	viewer := seedUser(t, env.db, "history_viewer", store.RoleUser)
	shared := seedDeck(t, env.db, owner.ID)
	_, sharedNote := seedHistoryNote(t, env, shared, owner.ID, "shared Q", "shared A", nil)
	var sharedCard store.Card
	if err := env.db.Where("note_id = ?", sharedNote.ID).First(&sharedCard).Error; err != nil {
		t.Fatalf("load shared card: %v", err)
	}
	private := seedDeck(t, env.db, owner.ID)
	_, privateCard := seedHistoryNote(t, env, private, owner.ID, "private Q", "private A", nil)
	ownDeck := seedDeck(t, env.db, viewer.ID)
	_, ownCard := seedHistoryNote(t, env, ownDeck, viewer.ID, "own Q", "own A", nil)
	day := reviewday.Day(env.now, time.UTC, 4)

	grants := store.NewGrantStore(env.db)
	if err := grants.Grant(context.Background(), shared.ID, viewer.ID, store.RoleReader, store.Ptr(owner.ID)); err != nil {
		t.Fatalf("grant viewer: %v", err)
	}
	viewerShared := seedHistoryReview(t, env, sharedCard.ID, viewer.ID, env.now.Add(-3*time.Minute), day, 3)
	viewerPrivate := seedHistoryReview(t, env, privateCard.ID, viewer.ID, env.now.Add(-2*time.Minute), day, 3)
	viewerOwn := seedHistoryReview(t, env, ownCard.ID, viewer.ID, env.now.Add(-time.Minute), day, 3)
	ownerShared := seedHistoryReview(t, env, sharedCard.ID, owner.ID, env.now, day, 3)

	viewerKey := seedKey(t, env.keys, viewer.ID, []string{store.ScopeRead}, nil).Plaintext
	status, page, raw := getReviewHistory(t, env, viewerKey, "")
	if status != http.StatusOK {
		t.Fatalf("viewer GET /reviews status = %d body %s", status, raw)
	}
	if got, want := reviewHistoryIDs(page), []string{viewerOwn.PublicID, viewerShared.PublicID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("viewer visible ids = %v, want %v (owner %s and private %s must be hidden; body %s)",
			got, want, ownerShared.PublicID, viewerPrivate.PublicID, raw)
	}

	// A deck filter for a deck the caller cannot read is refused rather than silently returning an empty page.
	status, raw = doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews?deck="+private.PublicID, viewerKey, "")
	if status != http.StatusForbidden {
		t.Fatalf("unreadable deck filter status = %d, want 403 (body %s)", status, raw)
	}
	status, raw = doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews?deck=01920000-0000-7000-8000-000000000000", viewerKey, "")
	if status != http.StatusNotFound {
		t.Fatalf("unknown deck filter status = %d, want 404 (body %s)", status, raw)
	}

	// Revoking the grant hides the shared deck's content immediately.
	if err := grants.Revoke(context.Background(), shared.ID, viewer.ID); err != nil {
		t.Fatalf("revoke grant: %v", err)
	}
	_, page, _ = getReviewHistory(t, env, viewerKey, "")
	if got, want := reviewHistoryIDs(page), []string{viewerOwn.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("after revoke ids = %v, want only %v", got, want)
	}
	// Naming the revoked deck still fails the role check.
	status, raw = doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews?deck="+shared.PublicID, viewerKey, "")
	if status != http.StatusForbidden {
		t.Errorf("revoked deck filter status = %d, want 403 (body %s)", status, raw)
	}

	// Soft-deleting the note hides its reviewed card, even when the caller owns the deck.
	if err := store.NewNoteStore(env.db).Delete(context.Background(), sharedNote.ID); err != nil {
		t.Fatalf("delete note: %v", err)
	}
	if err := grants.Grant(context.Background(), shared.ID, viewer.ID, store.RoleReader, store.Ptr(owner.ID)); err != nil {
		t.Fatalf("regrant viewer: %v", err)
	}
	_, page, _ = getReviewHistory(t, env, viewerKey, "")
	if got, want := reviewHistoryIDs(page), []string{viewerOwn.PublicID}; !reflect.DeepEqual(got, want) {
		t.Errorf("after note delete ids = %v, want only %v", got, want)
	}

	// Hard-deleting a deck removes its cards and notes while preserving the review log row; history must not return
	// the deleted content and must not fail.
	if err := store.NewDeckStore(env.db).Delete(context.Background(), viewer.ID, ownDeck.ID); err != nil {
		t.Fatalf("delete own deck: %v", err)
	}
	status, page, raw = getReviewHistory(t, env, viewerKey, "")
	if status != http.StatusOK || len(page.Reviews) != 0 || page.NextCursor != "" {
		t.Fatalf("after deck delete = status %d page %+v (body %s), want an empty page", status, page, raw)
	}
	var remaining int64
	if err := env.db.Model(&store.Review{}).Where("user_id = ?", viewer.ID).Count(&remaining).Error; err != nil {
		t.Fatalf("count remaining reviews: %v", err)
	}
	if remaining != 3 {
		t.Errorf("remaining review rows = %d, want 3 (the log is append-only across content deletion)", remaining)
	}
	stats, err := env.api.Stats(context.Background(), viewer)
	if err != nil {
		t.Fatalf("Stats() error = %v", err)
	}
	if stats.ReviewsTotal != 3 {
		t.Errorf("Stats().ReviewsTotal = %d, want 3 even though history hides inaccessible or deleted cards", stats.ReviewsTotal)
	}

	// Scope: read-only access is required; a review-scope key still cannot read history.
	reviewOnly := seedKey(t, env.keys, viewer.ID, []string{store.ScopeReview}, nil).Plaintext
	status, raw = doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews", reviewOnly, "")
	if status != http.StatusForbidden || !strings.Contains(string(raw), CodeScopeRequired) {
		t.Errorf("review-only key status = %d body %s, want 403 %s", status, raw, CodeScopeRequired)
	}
}
