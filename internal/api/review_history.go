package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.nite07.com/nite/engram/internal/reviewday"
	"git.nite07.com/nite/engram/internal/store"
)

// ReviewHistoryItem is one rating event with enough live card content for a client or an AI assistant to identify
// and practise the reviewed item. The review log's grade_detail_json and scheduling internals stay private to the
// server: callers need the rating and item identity, not the submitted answer or FSRS working state.
type ReviewHistoryItem struct {
	ID          string            `json:"id"`
	ReviewedAt  time.Time         `json:"reviewed_at"`
	ReviewDay   string            `json:"review_day"`
	Rating      int               `json:"rating"`
	GradeSource string            `json:"grade_source"`
	StateBefore int               `json:"state_before"`
	ElapsedMS   *int              `json:"elapsed_ms,omitempty"`
	CardID      string            `json:"card_id"`
	NoteID      string            `json:"note_id"`
	DeckID      string            `json:"deck_id"`
	Template    string            `json:"template"`
	Fields      map[string]string `json:"fields"`
	Tags        []string          `json:"tags"`
	FieldOrder  []string          `json:"field_order"`
}

// ReviewHistoryPage is one newest-first page of the caller's review history. An empty NextCursor means the end.
type ReviewHistoryPage struct {
	Reviews    []ReviewHistoryItem `json:"reviews"`
	NextCursor string              `json:"next_cursor"`
}

// ListReviewHistory returns one page of the caller's own ratings for live cards in decks the caller can currently
// read. It is the shared service behind REST GET /api/v1/reviews and MCP get_review_history.
//
// Only r.user_id = the caller is queried; the endpoint never accepts another user id. The visibility condition is
// applied in the store together with the live-card joins, so a deleted card or a revoked grant cannot expose content
// through an old review row even when the same person has a historical count in get_stats. Day, when set, is either
// YYYY-MM-DD in the stored review_day calendar or "today" resolved with the caller's timezone and day cutoff.
func (a *API) ListReviewHistory(ctx context.Context, u *store.User, deckID uint64, day string, rating, limit int, cursor string) (ReviewHistoryPage, error) {
	if limit < 1 || limit > store.MaxReviewHistoryPageSize {
		return ReviewHistoryPage{}, InvalidRequest(fmt.Sprintf("limit must be between 1 and %d", store.MaxReviewHistoryPageSize))
	}
	if rating < 0 || rating > 4 {
		return ReviewHistoryPage{}, InvalidRequest("rating must be between 1 and 4")
	}
	day = strings.TrimSpace(day)
	if day == "today" {
		day = reviewday.Day(a.now(), reviewday.Location(u.Timezone), reviewday.ResolveCutoff(u.DayCutoffHour))
	} else if day != "" {
		parsed, err := time.Parse("2006-01-02", day)
		if err != nil || parsed.Format("2006-01-02") != day {
			return ReviewHistoryPage{}, InvalidRequest("day must be a YYYY-MM-DD date or today")
		}
	}
	if deckID != 0 {
		if _, err := a.RequireDeckRole(ctx, u.ID, deckID, store.RoleReader); err != nil {
			return ReviewHistoryPage{}, err
		}
	}
	cursor = strings.TrimSpace(cursor)

	rows, next, err := store.NewReviewStore(a.db).ListHistory(ctx, u.ID, store.ReviewHistoryFilter{
		Day:    day,
		DeckID: deckID,
		Rating: rating,
	}, limit, cursor)
	if err != nil {
		if errors.Is(err, store.ErrInvalidReviewCursor) {
			return ReviewHistoryPage{}, InvalidRequest("cursor is invalid")
		}
		a.logger.Error("list review history failed", "user_id", u.ID, "error", err)
		return ReviewHistoryPage{}, newServiceError(http.StatusInternalServerError, CodeInternal, "failed to load review history")
	}

	items := make([]ReviewHistoryItem, 0, len(rows))
	types := newNoteTypeCache(a.db)
	for _, row := range rows {
		view := types.load(ctx, &store.Note{NoteTypeID: row.NoteTypeID})
		items = append(items, ReviewHistoryItem{
			ID:          row.ReviewPublic,
			ReviewedAt:  row.ReviewedAt,
			ReviewDay:   row.ReviewDay,
			Rating:      row.Rating,
			GradeSource: row.GradeSource,
			StateBefore: row.StateBefore,
			ElapsedMS:   row.ElapsedMS,
			CardID:      row.CardPublic,
			NoteID:      row.NotePublic,
			DeckID:      row.DeckPublic,
			Template:    row.Template,
			Fields:      store.NoteFieldValues(row.FieldsJSON),
			Tags:        store.TagsOrEmpty(row.TagsJSON),
			FieldOrder:  fieldOrder(view.config),
		})
	}
	return ReviewHistoryPage{Reviews: items, NextCursor: next}, nil
}

// listReviewHistory serves REST GET /api/v1/reviews, scope: read. deck is a public deck id; the service checks the
// reader role, while an unknown deck is the same 404 as the other deck-scoped routes. Invalid numeric filters are
// rejected rather than silently defaulted, because an ignored filter would return rows the caller did not ask for.
func (a *API) listReviewHistory(c *gin.Context) {
	u, _ := CurrentUser(c)
	ctx := c.Request.Context()

	var deckID uint64
	if raw := strings.TrimSpace(c.Query("deck")); raw != "" {
		d, err := a.decks.ByPublicID(ctx, raw)
		if err != nil {
			abortNotFound(c)
			return
		}
		deckID = d.ID
	}
	limit := store.DefaultReviewHistoryPageSize
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			abortError(c, http.StatusBadRequest, CodeInvalidRequest, fmt.Sprintf("limit must be an integer between 1 and %d", store.MaxReviewHistoryPageSize))
			return
		}
		limit = v
	}
	rating := 0
	if raw := strings.TrimSpace(c.Query("rating")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 4 {
			abortError(c, http.StatusBadRequest, CodeInvalidRequest, "rating must be between 1 and 4")
			return
		}
		rating = v
	}
	page, err := a.ListReviewHistory(ctx, u, deckID, c.Query("day"), rating, limit, strings.TrimSpace(c.Query("cursor")))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}
