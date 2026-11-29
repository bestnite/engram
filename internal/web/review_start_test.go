package web

import (
	"encoding/json"
	"net/http"
	"testing"

	"git.nite07.com/nite/engram/internal/auth"
)

// reviewStart answers the review page's opening request with the queue and the first card's rendered faces. The page needs
// both, and a second round trip on a slow connection costs as much as the payload itself, so the response is the shape an
// action response already carries. These cases pin that shape, the empty queue, and the authorization the route inherits from
// the other SPA endpoints.
func TestReviewStartReturnsQueueWithFirstCardRendered(t *testing.T) {
	srv, db, ownerID, cookies, csrf := newNotesServer(t)
	deck := seedReviewDeck(t, db, ownerID, "Start deck")
	note := seedBasic(t, db, deck.ID, "Question", "Answer")
	wantCard := cardPublicIDOfNote(t, db, note.ID)

	rec := getWithCookies(t, srv, "/api/v1/review/start?deck="+deck.PublicID, cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/review/start = %d, want 200; body %s", rec.Code, snippet(rec.Body.String()))
	}
	var body queueBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v; body %s", err, snippet(rec.Body.String()))
	}
	if len(body.Cards) != 1 || body.Cards[0].CardID != wantCard {
		t.Fatalf("cards = %+v, want the single due card %q", body.Cards, wantCard)
	}
	if body.QueueSize != 1 || body.NewRemaining != 1 {
		t.Errorf("queue_size/new_remaining = %d/%d, want 1/1", body.QueueSize, body.NewRemaining)
	}
	if body.RenderedCard == nil {
		t.Fatal("rendered_card is absent: the page would need a second request for the card it is about to show")
	}
	if body.RenderedCard.CardID != wantCard {
		t.Errorf("rendered_card.card_id = %q, want %q", body.RenderedCard.CardID, wantCard)
	}
	if body.RenderedCard.Front.HTML == "" || body.RenderedCard.Back.HTML == "" {
		t.Error("rendered_card carries an empty face")
	}
	if body.RenderedCard.EditHref == "" {
		t.Error("rendered_card.edit_href is empty: the review page's edit entry would be missing")
	}

	// The render endpoint still answers for later cards, so the combined entry does not replace it.
	rendered := postJSON(srv, "/api/v1/review/render", map[string]any{
		"card_id": wantCard, "deck": []string{deck.PublicID},
	}, cookies, map[string]string{auth.CSRFHeaderName: csrf, frameOutputHeader: "1"})
	if rendered.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/review/render = %d, want 200 (body %s)", rendered.Code, snippet(rendered.Body.String()))
	}
}

func TestReviewStartEmptyQueueHasNoRenderedCard(t *testing.T) {
	srv, _, _, cookies, _ := newNotesServer(t)

	rec := getWithCookies(t, srv, "/api/v1/review/start", cookies)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/review/start = %d, want 200; body %s", rec.Code, snippet(rec.Body.String()))
	}
	var body queueBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Cards) != 0 || body.QueueSize != 0 || body.NewRemaining != 0 {
		t.Errorf("cards/queue_size/new_remaining = %d/%d/%d, want 0/0/0", len(body.Cards), body.QueueSize, body.NewRemaining)
	}
	if body.RenderedCard != nil {
		t.Errorf("rendered_card = %+v, want absent for an empty queue", body.RenderedCard)
	}
}

func TestReviewStartRejectsSignedOutCaller(t *testing.T) {
	srv, db, ownerID, _, _ := newNotesServer(t)
	deck := seedReviewDeck(t, db, ownerID, "Start signed-out deck")

	rec := getWithCookies(t, srv, "/api/v1/review/start?deck="+deck.PublicID, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/review/start without a session = %d, want 401; body %s", rec.Code, snippet(rec.Body.String()))
	}
}

func TestReviewStartRejectsMalformedDeck(t *testing.T) {
	srv, _, _, cookies, _ := newNotesServer(t)

	rec := getWithCookies(t, srv, "/api/v1/review/start?deck=not-a-public-id", cookies)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/v1/review/start with a malformed deck = %d, want 400; body %s", rec.Code, snippet(rec.Body.String()))
	}
}

func TestReviewStartRejectsUnreadableDeck(t *testing.T) {
	srv, db, ownerID, _, _ := newNotesServer(t)
	foreign := seedReviewDeck(t, db, ownerID, "Start foreign deck")
	_, strangerCookies, _ := createUserAndLogin(t, srv, db, "start-scope-stranger")

	rec := getWithCookies(t, srv, "/api/v1/review/start?deck="+foreign.PublicID, strangerCookies)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /api/v1/review/start on an unreadable deck = %d, want 403; body %s", rec.Code, snippet(rec.Body.String()))
	}
}
