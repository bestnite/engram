package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultReviewHistoryPageSize is the number of review rows returned when the caller does not give a limit.
const DefaultReviewHistoryPageSize = 50

// MaxReviewHistoryPageSize caps one review-history page. The service layer rejects larger values rather than
// silently clamping them, because a caller that asked for more would otherwise get a page it did not request.
const MaxReviewHistoryPageSize = 200

// ErrInvalidReviewCursor means the cursor cannot be decoded. A malformed cursor is a request error rather than
// an empty page: restarting at the first page would make a client loop without noticing.
var ErrInvalidReviewCursor = errors.New("store: invalid review history cursor")

// ReviewHistoryFilter narrows the caller's review log. A zero Day, DeckID or Rating means that filter is not set.
// Day is an already-validated YYYY-MM-DD review-day string, not a timestamp; DeckID is a numeric primary key that
// the transport has resolved from a public id.
type ReviewHistoryFilter struct {
	Day    string
	DeckID uint64
	Rating int
}

// ReviewHistoryRow is one review with the live card/note/deck fields needed to show the reviewed item.
// Only reviews whose card, note and deck are still live and readable by the caller are returned by ListHistory,
// so every row has a usable card and note; deleted content never leaks into the response.
type ReviewHistoryRow struct {
	ReviewID     uint64    `gorm:"column:review_id"`
	ReviewPublic string    `gorm:"column:review_public_id"`
	Rating       int       `gorm:"column:rating"`
	GradeSource  string    `gorm:"column:grade_source"`
	ReviewedAt   time.Time `gorm:"column:reviewed_at"`
	ReviewDay    string    `gorm:"column:review_day"`
	ElapsedMS    *int      `gorm:"column:elapsed_ms"`
	StateBefore  int       `gorm:"column:state_before"`
	CardPublic   string    `gorm:"column:card_public_id"`
	NotePublic   string    `gorm:"column:note_public_id"`
	NoteTypeID   *uint64   `gorm:"column:note_type_id"`
	FieldsJSON   string    `gorm:"column:fields_json"`
	TagsJSON     string    `gorm:"column:tags_json"`
	Template     string    `gorm:"column:template"`
	DeckID       uint64    `gorm:"column:deck_id"`
	DeckPublic   string    `gorm:"column:deck_public_id"`
}

// ListHistory returns one newest-first page of the caller's own review log, joined to the live content it rated.
//
// The review log stores only numeric card ids and deliberately survives content deletion, so the joins are part of the
// delivery rule: a review is visible through this read model only while its card and note are live and its deck is still
// visible to the caller. The current visibility predicate is the same one the deck list and stats breakdown use, so a
// revoked grant or a deleted card cannot expose content through a historical row.
//
// Pagination is keyset-based on (reviewed_at, id), newest first. The tie-breaker is the numeric review id, so equal
// timestamps (which imported logs can contain) have a total order and a page boundary cannot duplicate or skip rows.
func (s *ReviewStore) ListHistory(ctx context.Context, userID uint64, filter ReviewHistoryFilter, limit int, cursor string) ([]ReviewHistoryRow, string, error) {
	if userID == 0 {
		return nil, "", fmt.Errorf("review history: user id is required")
	}
	if limit < 1 {
		limit = DefaultReviewHistoryPageSize
	}
	if limit > MaxReviewHistoryPageSize {
		limit = MaxReviewHistoryPageSize
	}

	q := s.db.WithContext(ctx).Table("reviews AS r").
		Joins("JOIN cards AS c ON c.id = r.card_id AND c.deleted_at IS NULL").
		Joins("JOIN notes AS n ON n.id = c.note_id AND n.deleted_at IS NULL").
		Joins("JOIN decks AS d ON d.id = n.deck_id").
		Where("r.user_id = ?", userID).
		Where("n.deck_id IN (?)", visibleDeckIDsQuery(s.db, userID))
	if filter.Day != "" {
		q = q.Where("r.review_day = ?", filter.Day)
	}
	if filter.DeckID != 0 {
		q = q.Where("n.deck_id = ?", filter.DeckID)
	}
	if filter.Rating != 0 {
		q = q.Where("r.rating = ?", filter.Rating)
	}
	if cursor != "" {
		at, id, err := decodeReviewCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		q = q.Where("(r.reviewed_at < ? OR (r.reviewed_at = ? AND r.id < ?))", at, at, id)
	}

	var rows []ReviewHistoryRow
	err := q.Select(`r.id AS review_id, r.public_id AS review_public_id, r.rating, r.grade_source,
			r.reviewed_at, r.review_day, r.elapsed_ms, r.state_before,
			c.public_id AS card_public_id, n.public_id AS note_public_id, n.note_type_id,
			n.fields_json, n.tags_json, c.template, d.id AS deck_id, d.public_id AS deck_public_id`).
		Order("r.reviewed_at DESC, r.id DESC").
		Limit(limit + 1).
		Scan(&rows).Error
	if err != nil {
		return nil, "", fmt.Errorf("review history: %w", err)
	}

	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = encodeReviewCursor(last.ReviewedAt, last.ReviewID)
	}
	return rows, next, nil
}

// encodeReviewCursor encodes the keyset position as base64url(unix_nano:review_id). The cursor is opaque to callers
// and contains no public id, so a client cannot mistake it for an entity identifier or construct one by hand.
func encodeReviewCursor(at time.Time, id uint64) string {
	raw := strconv.FormatInt(at.UTC().UnixNano(), 10) + ":" + strconv.FormatUint(id, 10)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeReviewCursor parses a cursor made by encodeReviewCursor. Any malformed input, including an empty or
// non-positive review id, returns ErrInvalidReviewCursor; callers must treat that as a rejected request.
func decodeReviewCursor(cursor string) (time.Time, uint64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, 0, ErrInvalidReviewCursor
	}
	parts := strings.SplitN(string(raw), ":", 2)
	if len(parts) != 2 {
		return time.Time{}, 0, ErrInvalidReviewCursor
	}
	nanos, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, 0, ErrInvalidReviewCursor
	}
	id, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || id == 0 {
		return time.Time{}, 0, ErrInvalidReviewCursor
	}
	return time.Unix(0, nanos).UTC(), id, nil
}
