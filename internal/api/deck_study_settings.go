package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"git.nite07.com/nite/engram/internal/store"
)

// DeckStudySettingsInput is the input for changing the caller's own daily study limits on a deck.
// A nil field means the field was omitted and keeps its stored value; 0 is a legal value meaning unlimited.
type DeckStudySettingsInput struct {
	NewPerDay     *int
	ReviewsPerDay *int
}

// UpdateDeckStudySettings changes the caller's own daily new-card and review limits on a deck (at least reader).
// REST and the built-in MCP share this one implementation.
//
// The limits belong to the caller alone: the owner writes the deck columns and a shared member writes their
// own deck_member_settings row, so changing one person's limits never changes anyone else's. A request that
// names neither field or carries a negative value is rejected before any role check or write.
func (a *API) UpdateDeckStudySettings(ctx context.Context, u *store.User, apiKeyID *uint64, deckID uint64, in DeckStudySettingsInput) (DeckResponse, error) {
	if in.NewPerDay == nil && in.ReviewsPerDay == nil {
		return DeckResponse{}, newServiceError(http.StatusBadRequest, CodeInvalidRequest, "")
	}
	if (in.NewPerDay != nil && *in.NewPerDay < 0) || (in.ReviewsPerDay != nil && *in.ReviewsPerDay < 0) {
		return DeckResponse{}, newServiceError(http.StatusBadRequest, CodeInvalidRequest, "")
	}
	deck, err := a.RequireDeckRole(ctx, u.ID, deckID, store.RoleReader)
	if err != nil {
		return DeckResponse{}, err
	}
	role := store.RoleOwner
	if deck.OwnerUserID != u.ID {
		role, err = a.grants.Role(ctx, deck.ID, u.ID)
		if err != nil {
			a.logger.Error("read deck role for study settings failed", "deck_id", deck.ID, "user_id", u.ID, "error", err)
			return DeckResponse{}, newServiceError(http.StatusInternalServerError, CodeInternal, "")
		}
		if !store.ValidRole(role) {
			return DeckResponse{}, newServiceError(http.StatusForbidden, CodeForbidden, "")
		}
	}
	current, err := a.decks.StudySettings(ctx, u.ID, deck)
	if err != nil {
		a.logger.Error("load study settings for update failed", "deck_id", deck.ID, "user_id", u.ID, "error", err)
		return DeckResponse{}, newServiceError(http.StatusInternalServerError, CodeInternal, "")
	}
	caps := current.Caps
	if in.NewPerDay != nil {
		caps.NewPerDay = *in.NewPerDay
	}
	if in.ReviewsPerDay != nil {
		caps.ReviewsPerDay = *in.ReviewsPerDay
	}
	if err := a.decks.SetStudySettings(ctx, u.ID, deck, nil, &caps); err != nil {
		if errors.Is(err, store.ErrInvalidDeckCap) {
			return DeckResponse{}, newServiceError(http.StatusBadRequest, CodeInvalidRequest, "")
		}
		a.logger.Error("set study settings failed", "deck_id", deck.ID, "user_id", u.ID, "error", err)
		return DeckResponse{}, newServiceError(http.StatusInternalServerError, CodeInternal, "")
	}
	a.auditor.Record(ctx, store.AuditEntry{
		UserID:     store.Ptr(u.ID),
		APIKeyID:   apiKeyID,
		Action:     store.ActionDeckCaps,
		TargetType: "deck",
		TargetID:   store.Ptr(deck.ID),
		Detail:     map[string]any{"new_per_day": caps.NewPerDay, "reviews_per_day": caps.ReviewsPerDay},
	})
	updated, err := a.decks.ByID(ctx, deck.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return DeckResponse{}, newServiceError(http.StatusNotFound, CodeNotFound, "")
		}
		a.logger.Error("reload deck after study settings change failed", "deck_id", deck.ID, "error", err)
		return DeckResponse{}, newServiceError(http.StatusInternalServerError, CodeInternal, "")
	}
	return a.ToDeckResponse(ctx, u.ID, *updated, role), nil
}

// deckStudySettingsRequest is the body of PATCH /api/v1/decks/:id/study-settings.
// Pointers distinguish an omitted field from an explicit 0, which means unlimited.
type deckStudySettingsRequest struct {
	NewPerDay     *int `json:"new_per_day"`
	ReviewsPerDay *int `json:"reviews_per_day"`
}

// patchDeckStudySettings changes the caller's own daily study limits on a deck (scope: review).
// Only JSON binding and wrapping live here; validation, per-user storage and auditing are in UpdateDeckStudySettings.
func (a *API) patchDeckStudySettings(c *gin.Context) {
	u, _ := CurrentUser(c)
	ctx := c.Request.Context()
	publicID, ok := pathPublicID(c, "id")
	if !ok {
		return
	}
	d, err := a.decks.ByPublicID(ctx, publicID)
	if err != nil {
		abortNotFound(c)
		return
	}
	var req deckStudySettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		abortError(c, http.StatusBadRequest, CodeInvalidRequest, "")
		return
	}
	resp, err := a.UpdateDeckStudySettings(ctx, u, CurrentAPIKeyID(c), d.ID, DeckStudySettingsInput{
		NewPerDay:     req.NewPerDay,
		ReviewsPerDay: req.ReviewsPerDay,
	})
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}
