package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"git.nite07.com/nite/engram/internal/store"
)

// seedHistoryReview writes one review row on the note's card.
func seedHistoryReview(t *testing.T, env *testEnv, noteID, userID uint64, day string, rating, stateBefore int, at time.Time) string {
	t.Helper()
	var card store.Card
	if err := env.db.Where("note_id = ?", noteID).First(&card).Error; err != nil {
		t.Fatalf("load card: %v", err)
	}
	r := store.Review{
		CardID: card.ID, UserID: userID, Rating: rating, GradeSource: "self",
		ReviewedAt: at, ReviewDay: day, StateBefore: stateBefore,
	}
	if err := env.db.Create(&r).Error; err != nil {
		t.Fatalf("create review: %v", err)
	}
	return r.PublicID
}

// TestReviewHistory covers the filters shared by REST and MCP. env.now is 2026-10-02 12:00 UTC.
func TestReviewHistory(t *testing.T) {
	env := newTestEnv(t, 60, 60)
	ctx := context.Background()
	owner := seedUser(t, env.db, "history_owner", store.RoleUser)
	other := seedUser(t, env.db, "history_other", store.RoleUser)
	deck, note := newDeckWithNote(t, env, owner.ID)
	at := env.now.Add(-time.Hour)
	first := seedHistoryReview(t, env, note.ID, owner.ID, "2026-10-02", 1, 0, at)
	second := seedHistoryReview(t, env, note.ID, owner.ID, "2026-10-02", 3, 1, at.Add(time.Minute))
	old := seedHistoryReview(t, env, note.ID, owner.ID, "2026-10-01", 3, 2, at.Add(-24*time.Hour))
	seedHistoryReview(t, env, note.ID, other.ID, "2026-10-02", 4, 0, at)

	cases := []struct {
		name  string
		in    ReviewHistoryInput
		want  []string
		total int64
	}{
		{name: "today by default, own rows only", want: []string{first, second}, total: 2},
		{name: "an earlier day", in: ReviewHistoryInput{Day: "2026-10-01"}, want: []string{old}, total: 1},
		{name: "one deck", in: ReviewHistoryInput{DeckID: deck.PublicID}, want: []string{first, second}, total: 2},
		{name: "new cards only", in: ReviewHistoryInput{NewOnly: true}, want: []string{first}, total: 1},
		{name: "by rating", in: ReviewHistoryInput{Rating: 3}, want: []string{second}, total: 1},
		{name: "second page", in: ReviewHistoryInput{Limit: 1, Offset: 1}, want: []string{second}, total: 2},
		{name: "a day without reviews", in: ReviewHistoryInput{Day: "2026-09-01"}, want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := env.api.ReviewHistory(ctx, owner, tc.in)
			if err != nil {
				t.Fatalf("ReviewHistory() error = %v", err)
			}
			got := []string{}
			for _, r := range res.Reviews {
				got = append(got, r.ReviewID)
				if r.DeckID != deck.PublicID || r.NoteID != note.PublicID || len(r.Fields) == 0 {
					t.Errorf("entry = %+v, want the deck, note and fields", r)
				}
			}
			if !slices.Equal(got, tc.want) || res.Total != tc.total {
				t.Errorf("reviews = %v (total %d), want %v (total %d)", got, res.Total, tc.want, tc.total)
			}
		})
	}
}

// TestReviewHistoryRefusals covers rejected input and content the caller may no longer read.
func TestReviewHistoryRefusals(t *testing.T) {
	env := newTestEnv(t, 60, 60)
	ctx := context.Background()
	owner := seedUser(t, env.db, "refusal_owner", store.RoleUser)
	reader := seedUser(t, env.db, "refusal_reader", store.RoleUser)
	deck, note := newDeckWithNote(t, env, owner.ID)
	grants := store.NewGrantStore(env.db)
	if err := grants.Grant(ctx, deck.ID, reader.ID, store.RoleReader, store.Ptr(owner.ID)); err != nil {
		t.Fatalf("grant: %v", err)
	}
	seedHistoryReview(t, env, note.ID, reader.ID, "2026-10-02", 3, 0, env.now)

	for _, tc := range []struct {
		name string
		in   ReviewHistoryInput
		want int
	}{
		{name: "malformed day", in: ReviewHistoryInput{Day: "today"}, want: http.StatusBadRequest},
		{name: "rating out of range", in: ReviewHistoryInput{Rating: 5}, want: http.StatusBadRequest},
		{name: "negative offset", in: ReviewHistoryInput{Offset: -1}, want: http.StatusBadRequest},
		{name: "unknown deck", in: ReviewHistoryInput{DeckID: "01a00000-0000-7000-8000-000000000000"}, want: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := env.api.ReviewHistory(ctx, reader, tc.in)
			if err == nil || asServiceError(err).Status != tc.want {
				t.Fatalf("ReviewHistory() error = %v, want status %d", err, tc.want)
			}
		})
	}

	if err := grants.Revoke(ctx, deck.ID, reader.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	res, err := env.api.ReviewHistory(ctx, reader, ReviewHistoryInput{})
	if err != nil || res.Total != 0 || len(res.Reviews) != 0 {
		t.Errorf("after revoke = %+v (%v), want an empty history", res, err)
	}
	if _, err := env.api.ReviewHistory(ctx, reader, ReviewHistoryInput{DeckID: deck.PublicID}); err == nil {
		t.Errorf("naming a revoked deck succeeded, want a refusal")
	}
}

// TestReviewHistoryREST covers GET /api/v1/reviews: the scope gate and unreadable query parameters.
func TestReviewHistoryREST(t *testing.T) {
	cases := []struct {
		name   string
		scopes []string
		query  string
		want   int
	}{
		{name: "read scope", scopes: []string{store.ScopeRead}, query: "?new_only=true&limit=10", want: http.StatusOK},
		{name: "review scope only", scopes: []string{store.ScopeReview}, want: http.StatusForbidden},
		{name: "non-numeric rating", scopes: []string{store.ScopeRead}, query: "?rating=hard", want: http.StatusBadRequest},
		{name: "bad boolean", scopes: []string{store.ScopeRead}, query: "?new_only=maybe", want: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, 60, 60)
			user := seedUser(t, env.db, "history_rest", store.RoleUser)
			_, note := newDeckWithNote(t, env, user.ID)
			seedHistoryReview(t, env, note.ID, user.ID, "2026-10-02", 3, 0, env.now)
			key := seedKey(t, env.keys, user.ID, tc.scopes, nil)
			status, body := doJSON(t, env.router(), http.MethodGet, "/api/v1/reviews"+tc.query, key.Plaintext, "")
			if status != tc.want {
				t.Fatalf("GET reviews = %d, want %d (body %s)", status, tc.want, body)
			}
			if tc.want != http.StatusOK {
				return
			}
			var res ReviewHistoryResult
			if err := json.Unmarshal(body, &res); err != nil || res.Total != 1 || res.Reviews[0].StateBefore != store.CardStateNew {
				t.Errorf("GET reviews body = %s (%v), want one first-time review", body, err)
			}
		})
	}
}
