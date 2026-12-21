package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"git.nite07.com/nite/engram/internal/store"
)

// Page sizes of the review history; REST and MCP share them.
const (
	DefaultReviewHistoryLimit = 100
	MaxReviewHistoryLimit     = 500
)

// ReviewHistoryInput selects one page of the caller's review log for one review day.
type ReviewHistoryInput struct {
	Day     string // YYYY-MM-DD review day; empty means the caller's current one
	DeckID  string // deck external id; empty means every visible deck
	Rating  int    // 1..4; 0 means any rating
	NewOnly bool   // only the first-time reviews: the cards studied as new that day
	Limit   int    // 0 means DefaultReviewHistoryLimit
	Offset  int
}

// ReviewHistoryEntry is one review together with the content of the card it rated.
type ReviewHistoryEntry struct {
	ReviewID    string            `json:"review_id"`
	CardID      string            `json:"card_id"`
	NoteID      string            `json:"note_id"`
	DeckID      string            `json:"deck_id"`
	ReviewedAt  time.Time         `json:"reviewed_at"`
	Rating      int               `json:"rating"`
	StateBefore string            `json:"state_before"`
	Fields      map[string]string `json:"fields"`
	Tags        []string          `json:"tags"`
}

// ReviewHistoryResult is one page of the history; Total counts every review matching the filters.
type ReviewHistoryResult struct {
	Day     string               `json:"day"`
	Total   int64                `json:"total"`
	Limit   int                  `json:"limit"`
	Offset  int                  `json:"offset"`
	Reviews []ReviewHistoryEntry `json:"reviews"`
}

// reviewStateNames maps reviews.state_before (0..3) to the state names the due queue uses.
var reviewStateNames = [...]string{store.CardStateNew, store.CardStateLearning, store.CardStateReview, store.CardStateRelearning}

// ReviewHistory returns what the caller reviewed on one review day, oldest first (scope: read).
//
// Only the caller's own log is read, and only for decks still visible to them: a revoked share must not keep
// exposing the deck's content through old reviews. Deleted notes and cards are left out for the same reason.
func (a *API) ReviewHistory(ctx context.Context, u *store.User, in ReviewHistoryInput) (ReviewHistoryResult, error) {
	day := strings.TrimSpace(in.Day)
	if day == "" {
		day = a.reviewDay(u)
	} else if _, err := time.Parse(time.DateOnly, day); err != nil {
		return ReviewHistoryResult{}, InvalidRequest("day must be YYYY-MM-DD")
	}
	if in.Rating < 0 || in.Rating > 4 {
		return ReviewHistoryResult{}, InvalidRequest("rating must be between 1 and 4")
	}
	if in.Offset < 0 || in.Limit < 0 {
		return ReviewHistoryResult{}, InvalidRequest("limit and offset must not be negative")
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultReviewHistoryLimit
	}
	limit = min(limit, MaxReviewHistoryLimit)

	internal := func(step string, err error) (ReviewHistoryResult, error) {
		a.logger.Error("review history failed", "step", step, "user_id", u.ID, "error", err)
		return ReviewHistoryResult{}, newServiceError(http.StatusInternalServerError, CodeInternal, "failed to load the review history")
	}

	var deckIDs []uint64
	if publicID := strings.TrimSpace(in.DeckID); publicID != "" {
		d, err := a.DeckByPublicID(ctx, publicID)
		if err != nil {
			return ReviewHistoryResult{}, err
		}
		if _, err := a.RequireDeckRole(ctx, u.ID, d.ID, store.RoleReader); err != nil {
			return ReviewHistoryResult{}, err
		}
		deckIDs = []uint64{d.ID}
	} else {
		ids, err := a.decks.VisibleIDs(ctx, u.ID)
		if err != nil {
			return internal("decks", err)
		}
		deckIDs = ids
	}

	out := ReviewHistoryResult{Day: day, Limit: limit, Offset: in.Offset, Reviews: []ReviewHistoryEntry{}}
	if len(deckIDs) == 0 {
		return out, nil
	}

	query := func() *gorm.DB {
		q := a.db.WithContext(ctx).Model(&store.Review{}).
			Joins("JOIN cards ON cards.id = reviews.card_id AND cards.deleted_at IS NULL").
			Joins("JOIN notes ON notes.id = cards.note_id AND notes.deleted_at IS NULL").
			Where("reviews.user_id = ? AND reviews.review_day = ? AND notes.deck_id IN ?", u.ID, day, deckIDs)
		if in.Rating != 0 {
			q = q.Where("reviews.rating = ?", in.Rating)
		}
		if in.NewOnly {
			q = q.Where("reviews.state_before = ?", 0)
		}
		return q
	}
	if err := query().Count(&out.Total).Error; err != nil {
		return internal("count", err)
	}

	var rows []struct {
		PublicID     string
		CardPublicID string
		NoteID       uint64
		ReviewedAt   time.Time
		Rating       int
		StateBefore  int
	}
	err := query().
		Select("reviews.public_id, cards.public_id AS card_public_id, cards.note_id, reviews.reviewed_at, reviews.rating, reviews.state_before").
		Order("reviews.reviewed_at ASC, reviews.id ASC").
		Limit(limit).Offset(in.Offset).Scan(&rows).Error
	if err != nil {
		return internal("reviews", err)
	}
	if len(rows) == 0 {
		return out, nil
	}

	noteIDs := make([]uint64, 0, len(rows))
	for _, r := range rows {
		noteIDs = append(noteIDs, r.NoteID)
	}
	notes, err := a.notes.ByIDs(ctx, noteIDs)
	if err != nil {
		return internal("notes", err)
	}
	noteDeckIDs := make([]uint64, 0, len(notes))
	for _, n := range notes {
		noteDeckIDs = append(noteDeckIDs, n.DeckID)
	}
	decks, err := a.decks.ByIDs(ctx, noteDeckIDs)
	if err != nil {
		return internal("note decks", err)
	}

	for _, r := range rows {
		note, ok := notes[r.NoteID]
		if !ok {
			continue
		}
		entry := ReviewHistoryEntry{
			ReviewID:   r.PublicID,
			CardID:     r.CardPublicID,
			NoteID:     note.PublicID,
			ReviewedAt: r.ReviewedAt.UTC(),
			Rating:     r.Rating,
			Fields:     store.NoteFieldValues(note.FieldsJSON),
			Tags:       store.TagsOrEmpty(note.TagsJSON),
		}
		if d, ok := decks[note.DeckID]; ok {
			entry.DeckID = d.PublicID
		}
		if r.StateBefore >= 0 && r.StateBefore < len(reviewStateNames) {
			entry.StateBefore = reviewStateNames[r.StateBefore]
		}
		out.Reviews = append(out.Reviews, entry)
	}
	return out, nil
}

// reviewHistory is GET /api/v1/reviews (scope: read).
func (a *API) reviewHistory(c *gin.Context) {
	u, _ := CurrentUser(c)
	in := ReviewHistoryInput{Day: c.Query("day"), DeckID: c.Query("deck")}
	// A filter the server cannot read is rejected: ignoring it would answer with an unfiltered log.
	for name, dst := range map[string]*int{"rating": &in.Rating, "limit": &in.Limit, "offset": &in.Offset} {
		if raw := c.Query(name); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				abortError(c, http.StatusBadRequest, CodeInvalidRequest, "")
				return
			}
			*dst = v
		}
	}
	if raw := c.Query("new_only"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			abortError(c, http.StatusBadRequest, CodeInvalidRequest, "")
			return
		}
		in.NewOnly = v
	}
	res, err := a.ReviewHistory(c.Request.Context(), u, in)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}
