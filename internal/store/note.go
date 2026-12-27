package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"git.nite07.com/nite/engram/internal/notetype"
)

var (
	// ErrNoteDeckRequired means the note names no owning deck.
	ErrNoteDeckRequired = errors.New("note deck is required")
	// ErrNoteTypeRequired means the note names no note type.
	ErrNoteTypeRequired = errors.New("note type is required")
	// ErrNoteTagRequired means a bulk tag operation was given no tag name.
	ErrNoteTagRequired = errors.New("note tag is required")
)

// List status values: active is the default (excludes soft-deleted rows), deleted sees only soft-deleted rows,
// all sees both, and suspended sees live notes with at least one undeleted card the viewer suspended.
// Stable English constants, so bare strings do not scatter across handlers.
const (
	NoteStatusActive    = "active"
	NoteStatusDeleted   = "deleted"
	NoteStatusAll       = "all"
	NoteStatusSuspended = "suspended"
)

// DefaultNotePageSize is the per-page row count of the card list; the design only requires pagination to work, it is not user-configurable.
const DefaultNotePageSize = 50

// MaxNotePageSize caps the rows per page: clients may send any per_page, but without a cap one request can drain the whole database
// (rate limiting does not cover the memory of a single request). The cap is enforced in the shared NormalizeNoteListOptions,
// so REST, MCP and store.List agree.
const MaxNotePageSize = 200

// MaxNotePage caps the page number: with a huge page, (page-1)*perPage overflows int into a negative offset,
// handing LIMIT/OFFSET an illegal value; pages beyond the bound are treated as "past the last page" (empty result).
const MaxNotePage = 1_000_000

// NoteListOptions holds the card list query criteria (paging, search, tag and status filters).
type NoteListOptions struct {
	DeckID uint64
	// Page starts at 1; values below 1 are treated as 1.
	Page int
	// PerPage 0 falls back to DefaultNotePageSize.
	PerPage int
	// Query searches the note's field content (the text of every field, front/back alike), case-insensitively.
	// Every whitespace-separated term must occur; the terms need not be adjacent.
	Query string
	// Tag matches a tag in tags_json exactly (quoted boundaries, so a prefix does not match).
	Tag string
	// Status takes the constants above; an empty string equals NoteStatusActive.
	Status string
	// ViewerUserID is the user whose suspensions status=suspended matches. It is required for
	// NoteStatusSuspended and ignored for every other status.
	ViewerUserID uint64
}

// NormalizeNoteListOptions funnels the paging defaults and bounds into one place: Page below 1 becomes 1, above MaxNotePage
// becomes MaxNotePage, PerPage non-positive becomes DefaultNotePageSize, above MaxNotePageSize becomes MaxNotePageSize.
// All four entry points - REST handler, MCP tool, service and store.List - go through here first, so the same rule is not written
// out in several places (write it more than once and it will drift).
func NormalizeNoteListOptions(opts NoteListOptions) NoteListOptions {
	if opts.Page < 1 {
		opts.Page = 1
	}
	if opts.Page > MaxNotePage {
		opts.Page = MaxNotePage
	}
	if opts.PerPage <= 0 {
		opts.PerPage = DefaultNotePageSize
	}
	if opts.PerPage > MaxNotePageSize {
		opts.PerPage = MaxNotePageSize
	}
	return opts
}

// NoteStore wraps the notes table and implements the "generate cards from the note type" pipeline.
//
// Separating content from progress is the most important design principle of this project: note/card describe content only,
// the user's FSRS progress hangs off the card. So updating content must never rebuild a card (delete the old, insert a new one),
// or the progress is lost with it -- see the invariant notes on syncCards.
type NoteStore struct {
	db *gorm.DB
}

// NewNoteStore builds the note store.
func NewNoteStore(db *gorm.DB) *NoteStore { return &NoteStore{db: db} }

// NoteTypeFor resolves the note type of a note and decodes its config.
func (s *NoteStore) NoteTypeFor(ctx context.Context, n *Note) (*NoteType, notetype.Config, error) {
	return noteTypeFor(ctx, s.db, n)
}

// noteTypeFor resolves a note's note type inside the caller's transaction and checks that it belongs to the note's deck.
func noteTypeFor(ctx context.Context, tx *gorm.DB, n *Note) (*NoteType, notetype.Config, error) {
	if n.NoteTypeID == nil || *n.NoteTypeID == 0 {
		return nil, notetype.Config{}, ErrNoteTypeRequired
	}
	var nt NoteType
	if err := tx.WithContext(ctx).First(&nt, "id = ?", *n.NoteTypeID).Error; err != nil {
		return nil, notetype.Config{}, fmt.Errorf("load note type %d: %w", *n.NoteTypeID, err)
	}
	if nt.DeckID != n.DeckID {
		return nil, notetype.Config{}, fmt.Errorf("note type %d belongs to deck %d, not deck %d", nt.ID, nt.DeckID, n.DeckID)
	}
	cfg, err := nt.Config()
	if err != nil {
		return nil, notetype.Config{}, err
	}
	return &nt, cfg, nil
}

// ParseFieldValues decodes fields_json into the map of field id to HTML value that the renderer and the media scanner read.
//
// An empty column counts as the empty map; corrupt data returns a readable English error, so a caller can decide whether
// to treat it as empty (the write path does, so pre-existing dirty data does not block an edit).
func ParseFieldValues(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]string{}, nil
	}
	var values map[string]string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, fmt.Errorf("decode fields_json: %w", err)
	}
	if values == nil {
		values = map[string]string{}
	}
	return values, nil
}

// NoteFieldValues is ParseFieldValues with corrupt data collapsed to the empty map, for read paths that must still render.
func NoteFieldValues(raw string) map[string]string {
	values, err := ParseFieldValues(raw)
	if err != nil {
		return map[string]string{}
	}
	return values
}

// extractNoteColumns moves the two optional values that live in their own columns out of the payload field map.
//
// The old note payload carried source_url and extra as fields; the new model stores them in notes.source_url and
// notes.extra_json, and they are not note type fields. A note type that declares a field of either name keeps it.
func extractNoteColumns(fields map[string]any, n *Note, cfg notetype.Config) map[string]any {
	declared := make(map[string]bool, len(cfg.Fields))
	for _, field := range cfg.Fields {
		declared[field.ID] = true
		declared[field.Name] = true
	}
	if !declared["source_url"] {
		if value, ok := fields["source_url"]; ok {
			n.SourceURL = nil
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				n.SourceURL = Ptr(text)
			}
			delete(fields, "source_url")
		}
	}
	if !declared["extra"] {
		if value, ok := fields["extra"]; ok {
			n.ExtraJSON = nil
			if value != nil {
				if raw, err := json.Marshal(value); err == nil && string(raw) != "null" {
					n.ExtraJSON = Ptr(string(raw))
				}
			}
			delete(fields, "extra")
		}
	}
	return fields
}

// PayloadFieldValues converts a transport field map into the stored form the note write path stores, so a preview can
// render unsaved content with the same field conversion and the same error for an unknown field name.
func PayloadFieldValues(cfg notetype.Config, fields map[string]any) (map[string]string, error) {
	return noteFieldValues(cfg, fields)
}

// noteFieldValues converts the payload field map into the stored form: the value of every field of the note type, keyed by
// field id, as an HTML string.
//
// A payload key may be a field id or a field name; both resolve to the same id, because a field name is the id a stock note
// type was created with. An unknown key is rejected and named, so a typo cannot silently drop content. A field the payload
// omits becomes the empty string: the payload describes the note's whole content, not a partial patch.
//
// The value conversion accepts the shapes the legacy editor sends: a string is HTML already, a string array becomes its items
// joined with <br>, and a boolean or number becomes its literal text. The permanent shape is the HTML string; the other
// shapes exist only while the Markdown editor is still in use and are removed with it.
func noteFieldValues(cfg notetype.Config, fields map[string]any) (map[string]string, error) {
	byID := make(map[string]notetype.Field, len(cfg.Fields))
	byName := make(map[string]string, len(cfg.Fields))
	for _, field := range cfg.Fields {
		byID[field.ID] = field
		byName[field.Name] = field.ID
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	values := make(map[string]string, len(cfg.Fields))
	for _, key := range keys {
		fieldID := key
		field, ok := byID[fieldID]
		if !ok {
			if id, named := byName[key]; named {
				fieldID = id
				field = byID[id]
			} else {
				return nil, fmt.Errorf("unknown field %q", key)
			}
		}
		html, err := fieldValueHTML(fields[key])
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", field.Name, err)
		}
		values[fieldID] = html
	}
	for _, field := range cfg.Fields {
		if _, ok := values[field.ID]; !ok {
			values[field.ID] = ""
		}
	}
	return values, nil
}

// NotePayloadError means a note write payload cannot be turned into stored field values: an unknown field
// name, or a field value whose shape the store does not accept. It is the client's error, not a storage
// failure, so every transport answers it as a request error instead of 500.
type NotePayloadError struct {
	Detail string
}

func (e *NotePayloadError) Error() string { return e.Detail }

// fieldValueHTML converts one payload value to the stored HTML string.
func fieldValueHTML(value any) (string, error) {
	switch typed := value.(type) {
	case nil:
		return "", nil
	case string:
		return typed, nil
	case []any:
		return joinFieldItems(typed)
	case []string:
		items := make([]any, len(typed))
		for i, item := range typed {
			items[i] = item
		}
		return joinFieldItems(items)
	case bool:
		if typed {
			return "true", nil
		}
		return "false", nil
	case float64:
		return jsonNumberText(typed), nil
	case int:
		return fmt.Sprintf("%d", typed), nil
	case int64:
		return fmt.Sprintf("%d", typed), nil
	case json.Number:
		return typed.String(), nil
	default:
		return "", fmt.Errorf("unsupported value type %T", value)
	}
}

// joinFieldItems converts an array value into one HTML string, one item per line.
func joinFieldItems(items []any) (string, error) {
	parts := make([]string, 0, len(items))
	for i, item := range items {
		html, err := fieldValueHTML(item)
		if err != nil {
			return "", fmt.Errorf("item %d: %w", i+1, err)
		}
		parts = append(parts, html)
	}
	return strings.Join(parts, "<br>"), nil
}

// jsonNumberText prints a JSON number in its simplest form, so 50 does not become 50.000000.
func jsonNumberText(value float64) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%v", value)
	}
	return string(raw)
}

// prepareNoteFields validates the payload against the note type, stores the field values, derives the search text and
// returns the cards this note should produce.
//
// Validation completes before the write so illegal content never lands in the database; the returned error is readable
// English naming the field. Card generation can fail on a template that does not parse, and that error is returned too,
// so the user sees the template problem instead of a silently missing card.
func (s *NoteStore) prepareNoteFields(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]notetype.GeneratedCard, map[string]string, error) {
	nt, cfg, err := noteTypeFor(ctx, tx, n)
	if err != nil {
		return nil, nil, err
	}
	// A note write shares the type's row so a delete cannot commit between this read and the note insert
	// (lockNoteTypeRow explains the ordering). A type the delete already removed fails this lock instead of
	// being resolved from a stale read.
	if err := lockNoteTypeRow(ctx, tx, nt.ID, "SHARE"); err != nil {
		return nil, nil, err
	}
	fields = extractNoteColumns(fields, n, cfg)
	values, err := noteFieldValues(cfg, fields)
	if err != nil {
		return nil, nil, fmt.Errorf("validate note fields: %w", &NotePayloadError{Detail: err.Error()})
	}
	// The editor inserts /media/<sha256> and [sound:<sha256>]; store them as deck-scoped names and register those
	// names in the same transaction, so the frame, media_notes, garbage collection and export all see the reference.
	mediaValues := mediaFieldValues(cfg, values)
	if err := normaliseNoteMediaNames(ctx, tx, n.DeckID, mediaValues); err != nil {
		return nil, nil, fmt.Errorf("normalise note media names: %w", err)
	}
	for id, value := range mediaValues {
		values[id] = value
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return nil, nil, fmt.Errorf("encode note fields: %w", err)
	}
	n.FieldsJSON = string(raw)
	n.SearchText = noteSearchText(cfg, values)
	data := notetype.RenderData{
		Fields:   values,
		Tags:     TagsOrEmpty(n.TagsJSON),
		TypeName: nt.Name,
	}
	wanted, err := notetype.GenerateCards(cfg, data)
	if err != nil {
		return nil, nil, fmt.Errorf("generate cards: %w", err)
	}
	return wanted, values, nil
}

// actorKey is the context key used by note write validation: the acting user id of this write.
type actorKey struct{}

// WithActor marks the actor of this note write so pre-write validation can decide "is a newly introduced reference readable by me".
//
// Why actor is not an explicit parameter of the write methods: note writes are called by web / REST / MCP / package import / clone / CLI
// in many shapes, so passing actor through context keeps the write method signatures unchanged and lets the "pre-write validation" and "mapping rebuild" pair
// live in a single implementation. **Every external write entry point must call WithActor first** -- otherwise validation is silently skipped (the per-entry point
// privilege-escalation injection cases are exactly what guards this). actor 0 (unmarked) means the server itself is writing and validation is skipped.
func WithActor(ctx context.Context, userID uint64) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

// actorFromContext returns the actor of this write; 0 (the server writing on its own behalf) when unmarked.
func actorFromContext(ctx context.Context) uint64 {
	v, _ := ctx.Value(actorKey{}).(uint64)
	return v
}

// Save is the single entry point for note writes: pre-write validation, the write (create or update) and the mapping rebuild in one transaction.
//
// n.ID == 0 means create, otherwise update. Pre-write validation and the media_notes rebuild both converge here, so
// as long as the web editor / REST / MCP / package import / clone / CLI call it (or its InTx form), the rules do not drift.
func (s *NoteStore) Save(ctx context.Context, n *Note, fields map[string]any) ([]Card, error) {
	var cards []Card
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		created, err := s.SaveInTx(ctx, tx, n, fields)
		cards = created
		return err
	})
	if err != nil {
		return nil, err
	}
	return cards, nil
}

// SaveInTx performs the note write (create or update) in the transaction given by the caller, reusing the outer transaction.
// The only difference from Save is who owns the transaction: bulk import puts several notes in one transaction and the caller decides when to commit/roll back.
func (s *NoteStore) SaveInTx(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]Card, error) {
	if n == nil {
		return nil, errors.New("save note: note is required")
	}
	if n.ID == 0 {
		return s.createInTx(ctx, tx, n, fields)
	}
	return s.updateInTx(ctx, tx, n, fields)
}

// Create makes a new note; equivalent to Save (n.ID is 0). It is kept so "create a note" call sites read explicitly.
func (s *NoteStore) Create(ctx context.Context, n *Note, fields map[string]any) ([]Card, error) {
	return s.Save(ctx, n, fields)
}

// CreateInTx makes a new note in the transaction given by the caller (bulk import commits per batch); equivalent to SaveInTx.
func (s *NoteStore) CreateInTx(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]Card, error) {
	return s.SaveInTx(ctx, tx, n, fields)
}

// createInTx writes one new note in a transaction: pre-write validation first (references newly introduced by this write must be readable),
// then the note and its cards, and finally the rebuild of its media_notes mapping.
// If any step fails the whole thing rolls back, leaving no half state such as "a note without cards" or "a mapping inconsistent with the fields".
func (s *NoteStore) createInTx(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]Card, error) {
	if n.DeckID == 0 {
		return nil, ErrNoteDeckRequired
	}
	if n.TagsJSON == "" {
		// String defaults are given explicitly on the Go side by the store layer (models.go package comment).
		n.TagsJSON = "[]"
	}
	wanted, values, err := s.prepareNoteFields(ctx, tx, n, fields)
	if err != nil {
		return nil, err
	}
	_, cfg, err := noteTypeFor(ctx, tx, n)
	if err != nil {
		return nil, err
	}
	mediaValues := mediaFieldValues(cfg, values)
	// Pre-write validation: evaluate against the pre-write state (on create the old reference set is empty).
	if err := checkNewMediaRefs(ctx, tx, actorFromContext(ctx), n.DeckID, nil, mediaValues); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if n.CreatedAt.IsZero() {
		n.CreatedAt = now
	}
	n.UpdatedAt = now

	if err := tx.WithContext(ctx).Create(n).Error; err != nil {
		return nil, fmt.Errorf("create note: %w", err)
	}
	created, err := syncCards(tx, n.ID, wanted, now)
	if err != nil {
		return nil, err
	}
	if err := rebuildMediaNotes(ctx, tx, n.ID, n.DeckID, mediaValues); err != nil {
		return nil, err
	}
	return created, nil
}

// ByID loads a note that is not soft-deleted; a deleted note counts as absent (use Restore to bring it back).
func (s *NoteStore) ByID(ctx context.Context, id uint64) (*Note, error) {
	return s.byIDTx(ctx, s.db, id)
}

// byIDTx loads a note that is not soft-deleted on the given transaction/connection; UpdateInTx uses it to read the current content in the same transaction.
func (s *NoteStore) byIDTx(ctx context.Context, tx *gorm.DB, id uint64) (*Note, error) {
	var n Note
	if err := tx.WithContext(ctx).First(&n, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &n, nil
}

// Update changes a note's content and syncs its cards.
//
// The acceptance point: existing cards and their ids stay unchanged after an update. Sync only reuses old cards (matched by template,
// id unchanged) and inserts newly appearing templates, never deleting an existing row (see syncCards).
func (s *NoteStore) Update(ctx context.Context, n *Note, fields map[string]any) ([]Card, error) {
	return s.Save(ctx, n, fields)
}

// UpdateInTx updates the note and its cards in the transaction given by the caller (bulk import commits per batch).
// Same semantics as Update, only reusing the outer transaction; existing card ids and user progress stay unchanged.
func (s *NoteStore) UpdateInTx(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]Card, error) {
	return s.SaveInTx(ctx, tx, n, fields)
}

// updateInTx updates a note in a transaction: read the old content to compute the "old reference set", run pre-write validation
// against the pre-write state (references newly introduced by this write must be readable), write the note and cards, then **rebuild** its media_notes mapping.
func (s *NoteStore) updateInTx(ctx context.Context, tx *gorm.DB, n *Note, fields map[string]any) ([]Card, error) {
	if n.ID == 0 {
		return nil, errors.New("update note: id is required")
	}
	existing, err := s.byIDTx(ctx, tx, n.ID)
	if err != nil {
		return nil, err
	}
	if n.DeckID == 0 {
		n.DeckID = existing.DeckID
	}
	if n.NoteTypeID == nil {
		n.NoteTypeID = existing.NoteTypeID
	}
	wanted, values, err := s.prepareNoteFields(ctx, tx, n, fields)
	if err != nil {
		return nil, err
	}
	_, cfg, err := noteTypeFor(ctx, tx, n)
	if err != nil {
		return nil, err
	}
	_, oldCfg, err := noteTypeFor(ctx, tx, existing)
	if err != nil {
		return nil, err
	}
	mediaValues := mediaFieldValues(cfg, values)
	// Pre-write validation: evaluate against the pre-write state -- the old reference set comes from the fields currently in the database, and the write only happens once it passes.
	oldValues, perr := ParseFieldValues(existing.FieldsJSON)
	if perr != nil {
		// Corrupt fields count as an empty set: that neither waves new references through nor blocks editing because of pre-existing dirty data.
		oldValues = nil
	}
	if err := checkNewMediaRefs(ctx, tx, actorFromContext(ctx), n.DeckID, mediaFieldValues(oldCfg, oldValues), mediaValues); err != nil {
		return nil, err
	}
	if n.TagsJSON == "" {
		n.TagsJSON = existing.TagsJSON
	}
	now := time.Now().UTC()
	n.UpdatedAt = now

	updates := map[string]any{
		"note_type_id": *n.NoteTypeID,
		"fields_json":  n.FieldsJSON,
		"search_text":  n.SearchText,
		"tags_json":    n.TagsJSON,
		"source_url":   n.SourceURL,
		"extra_json":   n.ExtraJSON,
		"updated_at":   now,
	}
	if err := tx.WithContext(ctx).Model(&Note{}).Where("id = ?", n.ID).Updates(updates).Error; err != nil {
		return nil, fmt.Errorf("update note %d: %w", n.ID, err)
	}
	synced, err := syncCards(tx, n.ID, wanted, now)
	if err != nil {
		return nil, err
	}
	if err := rebuildMediaNotes(ctx, tx, n.ID, n.DeckID, mediaValues); err != nil {
		return nil, err
	}
	return synced, nil
}

// Delete soft-deletes a note: it writes notes.deleted_at only and touches no cards row.
// Progress on the cards must survive, so card invisibility is implemented by filtering in the query layer (CardStore), not by cascading writes to cards.
// Returns gorm.ErrRecordNotFound when the note is already deleted or absent.
func (s *NoteStore) Delete(ctx context.Context, id uint64) error {
	res := s.db.WithContext(ctx).Where("id = ?", id).Delete(&Note{})
	if res.Error != nil {
		return fmt.Errorf("delete note %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// RestoreInTx restores a soft-deleted note in the transaction given by the caller (bulk import commits per batch:
// when a soft-deleted external_ref is hit, restore it first, otherwise the following Update has no effect).
func (s *NoteStore) RestoreInTx(ctx context.Context, tx *gorm.DB, id uint64) error {
	res := tx.WithContext(ctx).Unscoped().Model(&Note{}).Where("id = ?", id).
		Updates(map[string]any{"deleted_at": nil})
	if res.Error != nil {
		return fmt.Errorf("restore note %d: %w", id, res.Error)
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// suspendedNoteExists matches live notes holding at least one undeleted card suspended by the
// viewer. It states the same rule as SuspendedNoteIDs, the definition of a note's suspended
// field: a note is suspended for a user when one of its undeleted cards has that user's
// card_states.suspended_at set.
const suspendedNoteExists = "EXISTS (SELECT 1 FROM cards c JOIN card_states cs ON cs.card_id = c.id WHERE c.note_id = notes.id AND c.deleted_at IS NULL AND cs.user_id = ? AND cs.suspended_at IS NOT NULL)"

// List pages through a deck's notes by criteria, returning the rows of this page and the total number of matches.
//
// Query conventions: paging is always LIMIT/OFFSET; fuzzy matching uses LIKE on a column lowered in Go,
// never PG-only ILIKE or an expression index. Search runs on search_text, the text of every searchable field
// (see whereNoteSearch), so front and back both hit; tags use a LIKE with quoted boundaries to match an array element exactly.
func (s *NoteStore) List(ctx context.Context, opts NoteListOptions) ([]Note, int64, error) {
	opts = NormalizeNoteListOptions(opts)
	if opts.Status == NoteStatusSuspended && opts.ViewerUserID == 0 {
		return nil, 0, nil
	}
	perPage := opts.PerPage
	page := opts.Page
	offset := (page - 1) * perPage

	// The query is rebuilt on every call, so reusing one *gorm.DB does not carry Count's statement state into Find.
	build := func() *gorm.DB {
		q := s.db.WithContext(ctx).Model(&Note{})
		switch opts.Status {
		case NoteStatusDeleted:
			q = q.Unscoped().Where("notes.deleted_at IS NOT NULL")
		case NoteStatusAll:
			q = q.Unscoped()
		case NoteStatusSuspended:
			q = q.Where(suspendedNoteExists, opts.ViewerUserID)
		default:
			// By default GORM's soft-delete scope excludes rows whose deleted_at is not null.
		}
		q = q.Where("notes.deck_id = ?", opts.DeckID)
		q = whereNoteSearch(q, opts.Query)
		if v := strings.TrimSpace(opts.Tag); v != "" {
			q = WhereNoteTagsAny(q, []string{v})
		}
		return q
	}

	var total int64
	if err := build().Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count notes for deck %d: %w", opts.DeckID, err)
	}
	var notes []Note
	if err := build().Order("notes.created_at DESC, notes.id DESC").
		Limit(perPage).Offset(offset).Find(&notes).Error; err != nil {
		return nil, 0, fmt.Errorf("list notes for deck %d: %w", opts.DeckID, err)
	}
	return notes, total, nil
}

// DeleteMany soft-deletes a set of notes (writes notes.deleted_at only, touches no cards row).
// Already-deleted or absent ids are not counted in the returned number; an empty ids slice returns (0, nil) right away.
// dryRun only counts "the rows that would be deleted" and performs no write at all.
func (s *NoteStore) DeleteMany(ctx context.Context, ids []uint64, dryRun bool) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if dryRun {
		var n int64
		if err := s.db.WithContext(ctx).Model(&Note{}).Where("id IN ?", ids).Count(&n).Error; err != nil {
			return 0, fmt.Errorf("count notes to delete: %w", err)
		}
		return n, nil
	}
	var affected int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id IN ?", ids).Delete(&Note{})
		if res.Error != nil {
			return fmt.Errorf("delete notes %v: %w", ids, res.Error)
		}
		affected = res.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// tagOp selects how the tag primitive merges; all three primitives converge on the single implementation applyTags.
type tagOp int

const (
	tagOpAdd tagOp = iota
	tagOpRemove
	tagOpSet
)

// AddTags appends tags to a set of notes (union), skipping rows whose result equals the old value (idempotent).
// Returns the number of rows that actually changed; only tags_json and updated_at are written, fields and cards are untouched.
func (s *NoteStore) AddTags(ctx context.Context, ids []uint64, tags []string, dryRun bool) (int64, error) {
	return s.applyTags(ctx, ids, tags, tagOpAdd, dryRun)
}

// RemoveTags drops the given tags from a set of notes (difference, preserving the original order).
// Returns the number of rows that actually changed; only tags_json and updated_at are written, fields and cards are untouched.
func (s *NoteStore) RemoveTags(ctx context.Context, ids []uint64, tags []string, dryRun bool) (int64, error) {
	return s.applyTags(ctx, ids, tags, tagOpRemove, dryRun)
}

// SetTags replaces the tags of a set of notes with the given list as a whole (preserving the list order).
// Returns the number of rows that actually changed; only tags_json and updated_at are written, fields and cards are untouched.
func (s *NoteStore) SetTags(ctx context.Context, ids []uint64, tags []string, dryRun bool) (int64, error) {
	return s.applyTags(ctx, ids, tags, tagOpSet, dryRun)
}

// applyTags is the sole implementation of the three tag primitives. Tags are normalized first (see NormalizeTags),
// then the new value is computed row by row: an unchanged value is skipped (no write, not counted in the return), only a different one writes tags_json + updated_at.
// Every read, merge and write shares one transaction, and the rows are locked on PostgreSQL, so two concurrent
// primitives cannot both write a value computed from the same old row and lose one addition. SQLite needs no lock:
// the production connection is a single one, which already serialises the transaction. Under dryRun it only counts and runs no UPDATE.
// Every write shares one transaction and a single failing row rolls it all back.
func (s *NoteStore) applyTags(ctx context.Context, ids []uint64, tags []string, op tagOp, dryRun bool) (int64, error) {
	clean := NormalizeTags(tags)
	if len(clean) == 0 {
		return 0, ErrNoteTagRequired
	}
	if len(ids) == 0 {
		return 0, nil
	}
	if dryRun {
		notes, err := loadNotesForTagging(ctx, s.db, ids, false)
		if err != nil {
			return 0, err
		}
		changes, err := planTagChanges(notes, clean, op)
		if err != nil {
			return 0, err
		}
		return int64(len(changes)), nil
	}
	var affected int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		notes, err := loadNotesForTagging(ctx, tx, ids, true)
		if err != nil {
			return err
		}
		changes, err := planTagChanges(notes, clean, op)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, ch := range changes {
			if err := tx.Model(&Note{}).Where("id = ?", ch.id).
				Updates(map[string]any{"tags_json": ch.raw, "updated_at": now}).Error; err != nil {
				return fmt.Errorf("update tags for note %d: %w", ch.id, err)
			}
		}
		affected = int64(len(changes))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return affected, nil
}

// loadNotesForTagging reads the rows a tag operation works on. When lock is set, PostgreSQL's SELECT ... FOR UPDATE
// makes a concurrent transaction wait and then re-read the committed value instead of merging into its stale copy;
// SQLite holds one write connection, and its parser rejects a locking clause, so it is left unlocked.
func loadNotesForTagging(ctx context.Context, db *gorm.DB, ids []uint64, lock bool) ([]Note, error) {
	q := db.WithContext(ctx)
	if lock && db.Dialector.Name() == "postgres" {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var notes []Note
	if err := q.Where("id IN ?", ids).Find(&notes).Error; err != nil {
		return nil, fmt.Errorf("load notes for tagging: %w", err)
	}
	return notes, nil
}

// tagChange is one row's new stored tags, computed from the row as read inside the transaction.
type tagChange struct {
	id  uint64
	raw string
}

// planTagChanges computes each row's post-operation tag list and keeps only the rows that actually change.
func planTagChanges(notes []Note, clean []string, op tagOp) ([]tagChange, error) {
	changes := make([]tagChange, 0, len(notes))
	for i := range notes {
		old, err := ParseTags(notes[i].TagsJSON)
		if err != nil {
			return nil, fmt.Errorf("note %d: %w", notes[i].ID, err)
		}
		var next []string
		switch op {
		case tagOpAdd:
			next = addTags(old, clean)
		case tagOpRemove:
			next = removeTags(old, clean)
		default:
			next = append([]string{}, clean...)
		}
		if equalTags(old, next) {
			continue
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return nil, fmt.Errorf("encode tags for note %d: %w", notes[i].ID, err)
		}
		changes = append(changes, tagChange{id: notes[i].ID, raw: string(raw)})
	}
	return changes, nil
}

// NormalizeTags normalizes a tag list: trims surrounding whitespace, drops empty strings, de-duplicates by first occurrence and keeps the order.
// The store's three tag primitives and the REST/MCP bulk service share it, so "add/remove/set" and request validation judge the same
// tag identically (one rule, one place to change).
func NormalizeTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" || containsString(out, t) {
			continue
		}
		out = append(out, t)
	}
	return out
}

// addTags returns the union of old and add: keep old's order, then append unseen tags in add's order.
func addTags(old, add []string) []string {
	out := append([]string{}, old...)
	for _, t := range add {
		if !containsString(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// removeTags returns old with the tags in remove dropped, keeping old's order.
func removeTags(old, remove []string) []string {
	out := make([]string, 0, len(old))
	for _, t := range old {
		if !containsString(remove, t) {
			out = append(out, t)
		}
	}
	return out
}

// equalTags reports whether two tag lists are exactly equal (order-sensitive); nil and an empty list count as equal.
func equalTags(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ParseTags decodes tags_json; an empty string counts as an empty array and corrupt data returns a readable English error.
func ParseTags(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	var tags []string
	if err := json.Unmarshal([]byte(raw), &tags); err != nil {
		return nil, fmt.Errorf("decode tags_json: %w", err)
	}
	return tags, nil
}

// TagsJSON serializes a tag slice into notes.tags_json; nil becomes "[]", so the column never holds an empty string.
// This is the only serialization entry point, shared by deck package export and REST writes (the output matches what writing it by hand at each site produced).
func TagsJSON(tags []string) string {
	if tags == nil {
		tags = []string{}
	}
	raw, err := json.Marshal(tags)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

// TagsOrEmpty decodes tags_json; corrupt data or null collapses into an empty array.
func TagsOrEmpty(raw string) []string {
	tags, err := ParseTags(raw)
	if err != nil || tags == nil {
		return []string{}
	}
	return tags
}

// WhereNoteTagsAny restricts to notes carrying any of the tags (union); no condition is added when tags is empty.
// The query must already bring in the notes table under the name notes (query notes directly or JOIN notes AS notes).
//
// tags_json is TEXT (the two-database compatibility convention forbids jsonb/array) and SQL cannot parse JSON across databases, so an array element is matched
// with a LIKE on its JSON encoding that has quoted boundaries: quotes inside an element are always escaped to \", bare quotes only appear at the boundaries,
// so "a" never hits inside "ab". The pattern is generated with the same JSON encoding used to write tags_json (covering quotes,
// backslashes and the <>& escapes); hand-assembling "tag" would make tags containing those characters unmatchable forever.
// Case-insensitive on both sides, with the same Unicode-aware rule on each: PostgreSQL's LOWER folds all of Unicode, while
// SQLite's built-in LOWER folds ASCII only, so SQLite compares through the Go function registered in sqlite_lower.go.
// The query pattern is folded with strings.ToLower, which is that same rule. Note list filtering and study-by-tag share it.
func WhereNoteTagsAny(q *gorm.DB, tags []string) *gorm.DB {
	if len(tags) == 0 {
		return q
	}
	fold := "LOWER(notes.tags_json)"
	if q.Dialector.Name() == "sqlite" {
		fold = sqliteLowerFunc + "(notes.tags_json)"
	}
	conds := make([]string, 0, len(tags))
	args := make([]any, 0, len(tags))
	for _, tag := range tags {
		conds = append(conds, fold+" LIKE ? ESCAPE '\\'")
		args = append(args, tagLikePattern(tag))
	}
	// Parentheses are explicit: when the OR is combined with outer AND conditions we cannot rely on GORM wrapping it automatically.
	return q.Where("("+strings.Join(conds, " OR ")+")", args...)
}

// tagLikePattern builds the LIKE pattern matching one array element in tags_json (already lowercased, wildcards escaped).
func tagLikePattern(tag string) string {
	raw, err := json.Marshal(tag)
	if err != nil {
		// JSON encoding of a string cannot fail; the fallback assembles it literally, matching the old implementation's behaviour.
		raw = []byte(`"` + tag + `"`)
	}
	return "%" + escapeLike(strings.ToLower(string(raw))) + "%"
}

// TagCount is one tag in a deck together with the number of notes carrying it.
type TagCount struct {
	Tag   string `json:"tag"`
	Notes int    `json:"notes"`
}

// DeckTagCounts aggregates the tags of the non-deleted notes in a deck with their note counts, ordered by tag name ascending.
// Tags are decoded and aggregated in Go: tags_json is TEXT and a JSON array cannot be expanded in SQL across databases.
// Rows with corrupt data count as untagged (TagsOrEmpty), so one dirty row does not drag down the whole list.
func (s *NoteStore) DeckTagCounts(ctx context.Context, deckID uint64) ([]TagCount, error) {
	var raws []string
	if err := s.db.WithContext(ctx).Model(&Note{}).
		Where("deck_id = ?", deckID).
		Pluck("tags_json", &raws).Error; err != nil {
		return nil, fmt.Errorf("load tags for deck %d: %w", deckID, err)
	}
	counts := map[string]int{}
	for _, raw := range raws {
		// Repeated tags within one note are counted once.
		for _, tag := range NormalizeTags(TagsOrEmpty(raw)) {
			counts[tag]++
		}
	}
	out := make([]TagCount, 0, len(counts))
	for tag, n := range counts {
		out = append(out, TagCount{Tag: tag, Notes: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out, nil
}

// escapeLike escapes the wildcards in a LIKE pattern so user input matches literally (together with ESCAPE '\\').
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// containsString reports whether a string slice contains the wanted value.
func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
