package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"git.nite07.com/nite/engram/internal/auth"
	"git.nite07.com/nite/engram/internal/notetype"
	"git.nite07.com/nite/engram/internal/store"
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

// TestReviewStartFrameRequestExtractsAudio pins that the opening request renders its inline first card through the
// same frame-ready path as POST /api/v1/review/render: a caller asking with X-Engram-Frame: 1 receives play markers
// and av_tags instead of literal [anki:tts] text, while a request without the header still keeps the raw tags.
func TestReviewStartFrameRequestExtractsAudio(t *testing.T) {
	srv, db, ownerID, cookies, _ := newNotesServer(t)
	deck := seedReviewDeck(t, db, ownerID, "Start audio deck")

	stock, ok := notetype.EngramStockByKind("basic")
	if !ok {
		t.Fatal("basic stock note type is missing")
	}
	cfg := stock.Config
	cfg.Templates = slices.Clone(cfg.Templates)
	cfg.Templates[0].QFormat = "{{front}}{{tts en_GB:front}}"
	cfg.Templates[0].AFormat = "{{FrontSide}}\n{{back}}"
	nt := &store.NoteType{DeckID: deck.ID, Name: stock.Name}
	if err := store.NewNoteTypeStore(db).Create(context.Background(), nt, cfg); err != nil {
		t.Fatalf("create TTS note type: %v", err)
	}
	note := &store.Note{DeckID: deck.ID, NoteTypeID: store.Ptr(nt.ID)}
	if _, err := store.NewNoteStore(db).Create(context.Background(), note, map[string]any{
		"front": "perspicacious", "back": "insightful",
	}); err != nil {
		t.Fatalf("create note: %v", err)
	}
	wantCard := cardPublicIDOfNote(t, db, note.ID)
	url := "/api/v1/review/start?deck=" + deck.PublicID

	plain := getWithCookies(t, srv, url, cookies)
	if plain.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/review/start without header = %d, want 200; body %s", plain.Code, snippet(plain.Body.String()))
	}
	var plainBody queueBody
	if err := json.Unmarshal(plain.Body.Bytes(), &plainBody); err != nil {
		t.Fatalf("decode plain response: %v", err)
	}
	if plainBody.RenderedCard == nil || !strings.Contains(plainBody.RenderedCard.Front.HTML, "[anki:tts lang=en_GB]perspicacious[/anki:tts]") {
		t.Errorf("non-frame review/start should keep literal TTS tags, got %+v", plainBody.RenderedCard)
	}

	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set(frameOutputHeader, "1")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/review/start with frame header = %d, want 200; body %s", rec.Code, snippet(rec.Body.String()))
	}
	var body queueBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode frame response: %v", err)
	}
	if body.RenderedCard == nil || body.RenderedCard.CardID != wantCard {
		t.Fatalf("rendered_card = %+v, want card %s", body.RenderedCard, wantCard)
	}
	front := body.RenderedCard.Front
	if strings.Contains(front.HTML, "anki:tts") || !strings.Contains(front.HTML, "[anki:play:q:0]") {
		t.Errorf("frame review/start front html = %q, want the TTS tag replaced by [anki:play:q:0]", front.HTML)
	}
	if len(front.AVTags) != 1 || front.AVTags[0].Kind != "tts" || front.AVTags[0].Side != "q" ||
		front.AVTags[0].Lang != "en_GB" || front.AVTags[0].FieldText != "perspicacious" {
		t.Errorf("frame review/start front av_tags = %+v, want the en_GB tts tag for perspicacious", front.AVTags)
	}
}
