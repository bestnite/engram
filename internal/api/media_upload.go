package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"git.nite07.com/nite/engram/internal/media"
	"git.nite07.com/nite/engram/internal/store"
)

// Direct media upload:
//   POST /api/v1/media                  upload one multipart file field named file (write)
//   POST /api/v1/media/uploads          issue a one-time upload ticket (write)
//   PUT  /api/v1/media/uploads/:token   upload raw bytes with the ticket (the ticket is the credential)
//
// The web upload routes (/media and /decks/:id/media) call UploadMedia below as well, so byte-limit validation, the
// per-user quota check, saving and the media.upload audit entry exist in exactly one place.

const (
	// mediaUploadPurpose is the purpose value of a media upload ticket in action_tokens.
	mediaUploadPurpose = "media_upload"
	// mediaUploadTTL is the ticket lifetime: long enough to upload one file, while making a leaked URL useless quickly.
	mediaUploadTTL = 15 * time.Minute
	// mediaUploadPathPrefix is the path prefix of the ticket upload endpoint, with the plaintext ticket right after it.
	mediaUploadPathPrefix = "/api/v1/media/uploads/"
	// mediaUploadCreateBodyLimit is the cap on the ticket issuance request body: one short JSON object.
	mediaUploadCreateBodyLimit = 64 << 10
	// mediaUploadMultipartOverheadBytes is the allowance above the single-file limit for multipart boundaries and part headers.
	mediaUploadMultipartOverheadBytes = 64 << 10
)

// Stable English texts for the media upload codes, shared with the error message registry. The web routes return
// the same strings for transport and storage failures, so web behavior did not change when the logic moved here.
const (
	mediaMissingFileMessage   = "no file part named file"
	mediaReadFailedMessage    = "could not read the uploaded file"
	mediaTooLargeMessage      = "file exceeds the configured upload limit"
	mediaInternalErrorMessage = "could not store the file"
	mediaUploadInvalidMessage = "The upload URL is invalid, expired or already used; request a new one."
)

// MediaUploadResult is the metadata returned by every successful direct media upload.
type MediaUploadResult struct {
	Sha256 string `json:"sha256"`
	Mime   string `json:"mime"`
	Bytes  int64  `json:"bytes"`
	URL    string `json:"url"`
}

// MediaQuotaError is returned by UploadMedia when the upload would exceed the user's media quota.
// It carries the usage numbers so the web route can render localized copy naming the limit and notify admins.
type MediaQuotaError struct {
	Used  int64
	Quota int64
}

func (e *MediaQuotaError) Error() string { return media.CodeQuotaExceeded }

// MediaUpload is the issuance result of POST /api/v1/media/uploads: send the bytes to UploadURL using Method.
type MediaUpload struct {
	UploadURL string    `json:"upload_url"`
	Method    string    `json:"method"`
	ExpiresAt time.Time `json:"expires_at"`
	// MaxBytes is the single-file byte limit in force at issuance, so callers can check themselves before uploading.
	MaxBytes int64 `json:"max_bytes"`
}

// mediaUploadTicket is the ticket content written into action_tokens.payload: the optional original file name
// (used only to classify text files) and the API key used for issuance (re-checked for validity at upload time).
type mediaUploadTicket struct {
	Filename string  `json:"filename,omitempty"`
	APIKeyID *uint64 `json:"api_key_id,omitempty"`
}

// UploadMedia validates, checks the quota, stores and audits one directly uploaded media file.
//
// It is the single implementation for the web upload routes, POST /api/v1/media and the ticket upload endpoint.
// The reader is consumed up to the configured single-file limit plus one byte; an upload over the limit is refused
// with media_too_large before anything is written to disk. The quota is checked before saving, using the deduplicated
// usage from store.UserMediaUsage: bytes whose sha256 is already charged to the user add nothing to the usage.
// A quota refusal returns *MediaQuotaError; every other rejection is a *ServiceError with a stable code.
func (a *API) UploadMedia(ctx context.Context, u *store.User, apiKeyID *uint64, filename string, r io.Reader) (*MediaUploadResult, error) {
	if u == nil {
		return nil, newServiceError(http.StatusInternalServerError, CodeMediaInternalError, mediaInternalErrorMessage)
	}
	if a.media == nil {
		a.logger.Error("media upload unavailable: media store is not configured", "user_id", u.ID)
		return nil, newServiceError(http.StatusInternalServerError, CodeMediaInternalError, mediaInternalErrorMessage)
	}
	fileLimit := media.ResolveMaxBytes(ctx, a.db)
	// Read bounded before touching the storage layer: memory use is bounded by the single-file limit and does not
	// grow with anything but upload concurrency; an oversized upload never reaches a temporary file.
	raw, err := io.ReadAll(io.LimitReader(r, fileLimit+1))
	if err != nil {
		a.logger.Info("media upload read failed", "user_id", u.ID, "error", err)
		return nil, newServiceError(http.StatusBadRequest, CodeMediaReadFailed, mediaReadFailedMessage)
	}
	if int64(len(raw)) > fileLimit {
		a.logger.Info("media upload rejected", "user_id", u.ID, "code", media.CodeTooLarge)
		return nil, newServiceError(http.StatusRequestEntityTooLarge, media.CodeTooLarge, mediaTooLargeMessage)
	}
	// Per-user total quota: checked only when a positive limit is configured; 0/unconfigured = unlimited.
	if quota := media.UserQuotaBytes(ctx, a.db, u); quota > 0 {
		usage, err := store.UserMediaUsage(ctx, a.db, u.ID)
		if err != nil {
			a.logger.Error("media quota usage lookup failed", "user_id", u.ID, "error", err)
			return nil, newServiceError(http.StatusInternalServerError, CodeMediaInternalError, mediaInternalErrorMessage)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		extra := int64(len(raw))
		if usage.Sha256[sha] {
			extra = 0
		}
		if usage.Bytes+extra > quota {
			a.logger.Info("media upload rejected",
				"user_id", u.ID, "code", media.CodeQuotaExceeded, "used", usage.Bytes, "quota", quota)
			return nil, &MediaQuotaError{Used: usage.Bytes, Quota: quota}
		}
	}
	saved, err := a.media.Save(ctx, bytes.NewReader(raw), media.SaveOptions{
		Limit:     fileLimit,
		Name:      filename,
		CreatedBy: store.Ptr(u.ID),
	})
	if err != nil {
		var me *media.Error
		if errors.As(err, &me) {
			status := http.StatusBadRequest
			if me.Code == media.CodeTooLarge {
				status = http.StatusRequestEntityTooLarge
			}
			a.logger.Info("media upload rejected", "user_id", u.ID, "code", me.Code, "error", err)
			return nil, newServiceError(status, me.Code, me.Msg)
		}
		a.logger.Info("media upload rejected", "user_id", u.ID, "code", CodeMediaInternalError, "error", err)
		return nil, newServiceError(http.StatusInternalServerError, CodeMediaInternalError, mediaInternalErrorMessage)
	}
	a.auditor.Record(ctx, store.AuditEntry{
		UserID:     store.Ptr(u.ID),
		APIKeyID:   apiKeyID,
		Action:     store.ActionMediaUpload,
		TargetType: "media",
		Detail:     map[string]any{"sha256": saved.Sha256, "mime": saved.Mime, "bytes": saved.Bytes},
	})
	return &MediaUploadResult{
		Sha256: saved.Sha256,
		Mime:   saved.Mime,
		Bytes:  saved.Bytes,
		URL:    "/media/" + saved.Sha256,
	}, nil
}

// CreateMediaUpload issues a one-time media upload ticket; shared by REST and MCP.
func (a *API) CreateMediaUpload(ctx context.Context, u *store.User, apiKeyID *uint64, filename string) (*MediaUpload, error) {
	payload, err := json.Marshal(mediaUploadTicket{Filename: filename, APIKeyID: apiKeyID})
	if err != nil {
		return nil, fmt.Errorf("encode media upload ticket: %w", err)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate media upload token: %w", err)
	}
	plaintext := base64.RawURLEncoding.EncodeToString(buf)
	now := a.now().UTC()
	row := &store.ActionToken{
		Purpose:   mediaUploadPurpose,
		UserID:    u.ID,
		TokenHash: store.HashActionToken(plaintext),
		Payload:   string(payload),
		CreatedAt: now,
		ExpiresAt: now.Add(mediaUploadTTL),
	}
	if err := a.tokens.Create(ctx, row); err != nil {
		return nil, err
	}
	return &MediaUpload{
		UploadURL: a.baseURL + mediaUploadPathPrefix + plaintext,
		Method:    http.MethodPut,
		ExpiresAt: row.ExpiresAt,
		MaxBytes:  media.ResolveMaxBytes(ctx, a.db),
	}, nil
}

// UploadMediaWithTicket consumes a media upload ticket and stores the raw request body.
//
// The ticket is consumed first and bytes are read after: an invalid ticket reads no bytes, and a presented ticket is
// spent even when the upload is later refused for size or quota, so the caller issues a new ticket.
// If the issuing account was disabled or the issuing API key was revoked or expired, the ticket is rejected as invalid.
func (a *API) UploadMediaWithTicket(ctx context.Context, token string, body io.Reader) (*MediaUploadResult, error) {
	invalid := newServiceError(http.StatusNotFound, CodeMediaUploadInvalid, "")
	now := a.now()
	tok, err := a.tokens.Consume(ctx, mediaUploadPurpose, token, now)
	if err != nil {
		if errors.Is(err, store.ErrActionTokenNotFound) || errors.Is(err, store.ErrActionTokenUsed) || errors.Is(err, store.ErrActionTokenExpired) {
			return nil, invalid
		}
		return nil, err
	}
	var ticket mediaUploadTicket
	if err := json.Unmarshal([]byte(tok.Payload), &ticket); err != nil {
		return nil, fmt.Errorf("decode media upload ticket: %w", err)
	}
	u, err := a.users.ByID(ctx, tok.UserID)
	if err != nil || u.Status != store.StatusActive {
		return nil, invalid
	}
	if ticket.APIKeyID != nil {
		k, err := a.keys.ByID(ctx, *ticket.APIKeyID)
		if err != nil || k.UserID != u.ID || store.ValidateAPIKey(k, now) != nil {
			return nil, invalid
		}
	}
	return a.UploadMedia(ctx, u, ticket.APIKeyID, ticket.Filename, body)
}

// writeMediaUploadError maps an upload service failure to the API error envelope.
func writeMediaUploadError(c *gin.Context, err error) {
	var qe *MediaQuotaError
	if errors.As(err, &qe) {
		abortError(c, http.StatusRequestEntityTooLarge, media.CodeQuotaExceeded, "")
		return
	}
	writeServiceError(c, err)
}

// handleUploadMedia is POST /api/v1/media (scope write): multipart field file.
func (a *API) handleUploadMedia(c *gin.Context) {
	u, _ := CurrentUser(c)
	ctx := c.Request.Context()
	fileLimit := media.ResolveMaxBytes(ctx, a.db)
	// Cap the whole request body before parsing the multipart: multipart parsing spills parts over the in-memory
	// threshold to a temp file, so without a cap an arbitrarily large body would be written to disk first.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, fileLimit+mediaUploadMultipartOverheadBytes)
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		if isRequestBodyTooLarge(err) {
			a.logger.Info("media upload rejected", "user_id", u.ID, "code", media.CodeTooLarge, "reason", "request body too large")
			abortError(c, http.StatusRequestEntityTooLarge, media.CodeTooLarge, mediaTooLargeMessage)
			return
		}
		abortError(c, http.StatusBadRequest, CodeMediaMissingFile, "")
		return
	}
	defer file.Close()
	name := ""
	if header != nil {
		name = header.Filename
	}
	result, err := a.UploadMedia(ctx, u, CurrentAPIKeyID(c), name, file)
	if err != nil {
		writeMediaUploadError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}

// handleCreateMediaUpload is POST /api/v1/media/uploads (application/json).
func (a *API) handleCreateMediaUpload(c *gin.Context) {
	u, _ := CurrentUser(c)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, mediaUploadCreateBodyLimit)
	var req struct {
		Filename string `json:"filename"`
	}
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		if isRequestBodyTooLarge(err) {
			abortError(c, http.StatusRequestEntityTooLarge, CodeInvalidRequest, "request body too large")
			return
		}
		abortError(c, http.StatusBadRequest, CodeInvalidRequest, "")
		return
	}
	upload, err := a.CreateMediaUpload(c.Request.Context(), u, CurrentAPIKeyID(c), req.Filename)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, upload)
}

// handleMediaUpload is PUT /api/v1/media/uploads/:token: the body is the raw media bytes.
//
// The access log records the path including the ticket; it is written when the request ends, by which time this
// request has consumed the ticket, so the plaintext in the log can no longer be used for any upload.
func (a *API) handleMediaUpload(c *gin.Context) {
	result, err := a.UploadMediaWithTicket(c.Request.Context(), c.Param("token"), c.Request.Body)
	if err != nil {
		writeMediaUploadError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}
