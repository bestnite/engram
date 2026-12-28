package store

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Migration is a one-off explicit migration for destructive changes AutoMigrate cannot perform
// (changing a column type, dropping a column, adding a non-null constraint, AGENTS.md §2.3 item 5).
// Name is a required stable English identifier: an unnamed destructive change cannot be tracked and must be rejected.
type Migration struct {
	Name string
	Up   func(tx *gorm.DB) error
}

// BuiltinMigrations is the ordered migration list; the order is the version (the i-th entry is version i+1).
// A new migration may only be appended at the end; never modify or reorder published entries.
var BuiltinMigrations = []Migration{
	{
		// The media primary key moves from an auto-increment id to the content sha256: dropping a column is outside
		// AutoMigrate's additive scope and needs an explicit migration. Only the primary key changes here; old references are not migrated.
		Name: "0001_media_primary_key_sha256",
		Up:   mediaPrimaryKeySha256,
	},
	{
		Name: "0002_nullable_day_cutoff",
		Up:   nullableDayCutoff,
	},
	{
		// Deck visibility (private / unlisted / public) is removed wholesale: a deck is visible only to its owner and to explicit grantees.
		// Dropping a column is outside AutoMigrate's additive scope and needs an explicit migration. Existing public/unlisted rows lose
		// that implicit visibility along with it — which is exactly the point of this change, so no data is rewritten, only the column dropped.
		Name: "0003_drop_deck_visibility",
		Up:   dropDeckVisibility,
	},
	{
		// Public ids move from the auto-increment primary key to public_id: backfill UUIDv7 for existing rows.
		// The column itself is added by AutoMigrate (nullable + unique index); this only fills in the values.
		// Neither SQLite nor PostgreSQL has a SQL function that generates UUIDv7, so they are generated row by row on the Go side.
		Name: "0004_backfill_public_ids",
		Up:   backfillPublicIDs,
	},
	{
		// The media_notes mapping table shipped without backfilling existing notes: on upgraded instances, media referenced by old notes
		// cannot be found in the mapping, so shared-deck members cannot read those images, and media reclamation treats them as unreferenced.
		// This scans every note (soft-deleted ones included, since they can be restored) and fills in the mapping, adding only.
		Name: "0005_backfill_media_notes",
		Up:   backfillMediaNotes,
	},
	{
		// Shared-deck members now use their own study settings: backfill deck_member_settings rows for existing grants.
		// The preset is the member's own default preset (that is the point of this change: no longer inheriting the owner's); the daily caps
		// keep the deck's current values, so a member sees the same daily card count after upgrading, and can change it later in deck settings.
		Name: "0006_backfill_member_settings",
		Up:   backfillMemberSettings,
	},
	{
		// Suspension moves from the card level (affecting everyone) to per user (card_states.suspended_at).
		// Existing card-level suspensions are migrated only to the deck owner: suspension was only ever possible for the owner, so it was the owner's decision;
		// shared members decide for themselves from now on and no longer inherit. After the migration cards.suspended_at is dropped, leaving no second source.
		Name: "0007_per_user_suspension",
		Up:   perUserSuspension,
	},
	{
		// Share links are removed outright, so the two tables that backed them are dropped rather than left behind empty.
		// AutoMigrate only adds tables, so dropping them needs an explicit versioned migration; DROP TABLE IF EXISTS keeps it safe on a fresh
		// install where AutoMigrate never created them and on a second run.
		Name: "0008_drop_share_link_tables",
		Up:   dropLegacyShareTables,
	},
	{
		// Import used to copy the exporter's preset name verbatim, so every import of a deck on the default preset added another preset called
		// "Default". The name is the default preset's identity: each duplicate was presented as a default preset by every reader that checks the
		// name, and the delete protection refuses that name, so the user could not remove any of them.
		// This renames the duplicates; it never deletes a row (see uniqueDefaultPresetNames).
		Name: "0009_unique_default_preset_names",
		Up:   uniqueDefaultPresetNames,
	},
	{
		// Deck archiving never had a route, tool or page that set it, so decks.archived_at was a column nothing wrote. It is dropped
		// rather than kept as a second, unused notion of "hidden deck" next to the per-user pause. Dropping a column is outside
		// AutoMigrate's additive scope and needs an explicit migration.
		Name: "0010_drop_deck_archived_at",
		Up:   dropDeckArchivedAt,
	},
	{
		// Note search moved from the JSON encoding of the fields to the derived notes.search_text column. AutoMigrate adds the
		// column empty, and a note written before the upgrade would never match a search, so this fills it for every existing note,
		// soft-deleted ones included because they can be restored.
		Name: "0011_backfill_note_search_text",
		Up:   backfillNoteSearchText,
	},
	{
		// Note content moves from the kind-based model to note types: one engram stock note type per (deck, kind), every field value
		// converted from Markdown to HTML with the audio/TTS/media rewrites, and source_url / extra moved to their own columns.
		// It refuses to run while an array item contains a newline, because the joined HTML cannot keep one item on one line.
		Name: "0012_convert_notes_to_note_types",
		Up:   convertNotesToNoteTypes,
	},
	{
		// The converted notes all have a note type, so notes.note_type_id becomes NOT NULL and notes.kind is dropped. Column
		// nullability and a column drop are outside AutoMigrate's additive scope and need an explicit migration.
		Name: "0013_notes_note_type_not_null",
		Up:   notesNoteTypeNotNull,
	},
	{
		// Mail templates are administrator-written HTML now, not Markdown. Every stored custom template is converted with the
		// same renderer and inline styles the built-in bodies carry, so a saved template keeps delivering the mail it
		// delivered before the change. The column keeps its name (body_md) to leave the HTTP API and the stored shape alone.
		Name: "0014_convert_mail_templates",
		Up:   convertMailTemplatesToHTML,
	},
	{
		// A note type's `_`-prefixed assets (fonts and other CSS-only files) are recorded in media_note_types so garbage
		// collection can see them. Types written before that reference set existed have no rows, so this derives the set
		// from each stored config; Replace makes a second run a no-op.
		Name: "0015_backfill_note_type_media",
		Up:   backfillNoteTypeMedia,
	},
	{
		// 0013 tightened notes.note_type_id, but the additive pass of a later start could loosen it again: the model
		// declared the column nullable while the database had it NOT NULL, and AutoMigrate alters a NOT NULL column to
		// nullable to match. This repeats 0013 for a database that took that path, because the model change alone never
		// tightens an existing column (AutoMigrate does not alter a nullable column to NOT NULL).
		Name: "0016_notes_note_type_not_null_repair",
		Up:   notesNoteTypeNotNullRepair,
	},
	{
		// 0012 converted note content to HTML but left the {{ruby:base|reading}} marker as source text, and a
		// {{tts:...}} wrapping a ruby stayed literal because its parameter split stopped inside the nested marker.
		// This expands both in every rich-text note field, soft-deleted notes included, following the old renderer's
		// rule so a marker it rejected stays literal. A second run finds no marker and writes nothing.
		Name: "0017_convert_note_ruby_shortcodes",
		Up:   convertNoteRubyShortcodes,
	},
	{
		// Deck descriptions are plain text, so no client needs a sandboxed frame to show one. An HTML description becomes
		// the text a reader saw, a Markdown one keeps its source, and the description_markdown flag column is dropped.
		// Dropping a column is outside AutoMigrate's additive scope and needs an explicit migration.
		Name: "0018_plain_text_deck_descriptions",
		Up:   plainTextDeckDescriptions,
	},
	{
		// A card whose template its note type cannot resolve - the "cloze:0" cards the pre-note-type parser
		// stored for {{c0::...}} - can never render, yet it sits in the review queue. Soft-deleting it is a data
		// repair AutoMigrate cannot express; card_states and reviews stay.
		Name: "0019_remove_unresolvable_cards",
		Up:   removeUnresolvableCards,
	},
	{
		// Rewrite maximum intervals outside 1..36500 to 36500, desired retentions outside (0, 1] to 0.9,
		// and step lists the scheduler refuses to their defaults. Stored values need repair because go-fsrs
		// replaces every parameter with its defaults for such a maximum interval or a negative step, and
		// the scheduler refuses a non-finite step, so the preset is unusable as stored.
		Name: "0020_repair_preset_scheduler_limits",
		Up:   repairPresetSchedulerLimits,
	},
	{
		// reviews gained a post-grade scheduled_days snapshot: interval_days alone cannot reproduce the stored
		// integer (a 1.5-day step stores 1 while rounding gives 2). Old rows are filled from floor(interval_days),
		// which is the value the scheduler records for the same interval.
		Name: "0021_backfill_review_scheduled_days",
		Up:   backfillReviewScheduledDays,
	},
	{
		// Every note type whose template grades cloze blanks now carries the shared metadata field, which the
		// cloze control reads its accepted alternative wordings from. A type stored before that rule was built
		// in lacks the field while its templates already use cloze_blanks, so this applies the same helper the
		// write path applies. A row whose field is already present keeps its id and values; a second run writes
		// nothing.
		Name: "0022_ensure_cloze_metadata_field",
		Up:   ensureClozeMetadataField,
	},
}

// backfillNoteSearchText computes notes.search_text for every existing note with the same rule the write path uses (noteSearchText).
// Rows are read in primary-key batches, so memory use is independent of the note count. A note whose fields fail to parse gets an
// empty search text: it cannot match a search, which is how the rest of the code treats corrupt fields.
// UpdateColumn leaves updated_at alone: the note's content did not change.
func backfillNoteSearchText(tx *gorm.DB) error {
	if !tx.Migrator().HasColumn("notes", "search_text") {
		return nil
	}
	const batchSize = 500
	var last uint64
	for {
		var batch []Note
		if err := tx.Unscoped().Select("id", "fields_json").Where("id > ?", last).
			Order("id ASC").Limit(batchSize).Find(&batch).Error; err != nil {
			return fmt.Errorf("backfill note search text: scan notes after id %d: %w", last, err)
		}
		if len(batch) == 0 {
			return nil
		}
		for _, n := range batch {
			last = n.ID
			text := ""
			if fields, err := ParseFields(n.FieldsJSON); err == nil {
				text = legacyNoteSearchText(fields)
			}
			if err := tx.Unscoped().Model(&Note{}).Where("id = ?", n.ID).
				UpdateColumn("search_text", text).Error; err != nil {
				return fmt.Errorf("backfill note search text: note %d: %w", n.ID, err)
			}
		}
	}
}

// legacyNoteSearchText is the search text rule migration 0011 used on the pre-conversion field map: every non-empty
// string value, in sorted key order, lowered and joined with a newline. The live write path builds the column from the
// note type's searchable fields instead (see note_search.go); this helper exists only so a database migrated through 0011
// keeps the value that migration wrote.
func legacyNoteSearchText(fields map[string]any) string {
	var parts []string
	var collect func(v any)
	collect = func(v any) {
		switch x := v.(type) {
		case string:
			if x != "" {
				parts = append(parts, x)
			}
		case map[string]any:
			keys := make([]string, 0, len(x))
			for key := range x {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				collect(x[key])
			}
		case []any:
			for _, child := range x {
				collect(child)
			}
		}
	}
	collect(fields)
	return strings.ToLower(strings.Join(parts, "\n"))
}

// dropDeckArchivedAt drops the decks.archived_at column.
//
// The column carries no index or constraint, so both databases drop it in place, as dropDeckVisibility does. A database already in the
// new shape (AutoMigrate builds decks without that column) is skipped.
func dropDeckArchivedAt(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("decks") || !m.HasColumn("decks", "archived_at") {
		return nil
	}
	var stmt string
	switch tx.Dialector.Name() {
	case "sqlite":
		stmt = "ALTER TABLE decks DROP COLUMN archived_at"
	case "postgres":
		stmt = "ALTER TABLE decks DROP COLUMN IF EXISTS archived_at"
	default:
		return fmt.Errorf("drop deck archived_at migration: unsupported dialect %q", tx.Dialector.Name())
	}
	return tx.Exec(stmt).Error
}

// uniqueDefaultPresetNames renames duplicate presets named DefaultPresetName, keeping one per owner.
//
// The oldest row of each owner keeps the name: it is the account's own default preset, created before any import, while every later row with that
// name is a copy left by an import. The later rows are renamed, not deleted: decks and deck_member_settings still point at them by id, so deleting
// would either orphan those references or force a repoint that changes a user's study settings. A renamed row stays attached to the decks that
// already use it, and the user can delete it afterwards if those decks are repointed.
//
// Each rename takes the first free "Imported (N)" name for that owner, N starting at 2, considering names renamed earlier in the same run, so no
// owner is left with two presets that share a name. Running the migration again finds no owner with more than one Default and renames nothing.
func uniqueDefaultPresetNames(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("presets") {
		return nil
	}
	var owners []uint64
	if err := tx.Model(&Preset{}).Where("name = ?", DefaultPresetName).
		Group("owner_user_id").Having("COUNT(*) > 1").
		Pluck("owner_user_id", &owners).Error; err != nil {
		return fmt.Errorf("unique default preset names: list owners with duplicate defaults: %w", err)
	}
	now := time.Now().UTC()
	for _, owner := range owners {
		var rows []Preset
		if err := tx.Select("id", "name", "created_at").
			Where("owner_user_id = ?", owner).
			Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return fmt.Errorf("unique default preset names: list presets of owner %d: %w", owner, err)
		}
		taken := make(map[string]bool, len(rows))
		defaults := make([]Preset, 0, 2)
		for _, p := range rows {
			taken[p.Name] = true
			if p.Name == DefaultPresetName {
				defaults = append(defaults, p)
			}
		}
		if len(defaults) < 2 {
			continue
		}
		for _, p := range defaults[1:] {
			name := nextFreeSuffixedName("Imported", taken)
			if err := tx.Model(&Preset{}).Where("id = ?", p.ID).
				Updates(map[string]any{"name": name, "updated_at": now}).Error; err != nil {
				return fmt.Errorf("unique default preset names: rename preset %d: %w", p.ID, err)
			}
			taken[name] = true
		}
	}
	return nil
}

// dropLegacyShareTables drops the two tables of the removed anonymous share-link transport.
// Both databases accept DROP TABLE IF EXISTS, so a fresh database (no such tables) and an upgrade take the same path.
func dropLegacyShareTables(tx *gorm.DB) error {
	switch tx.Dialector.Name() {
	case "sqlite", "postgres":
		for _, table := range []string{"share_links", "share_session_decks"} {
			if err := tx.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
				return fmt.Errorf("drop share link tables: drop %s: %w", table, err)
			}
		}
		return nil
	default:
		return fmt.Errorf("drop share link tables: unsupported dialect %q", tx.Dialector.Name())
	}
}

// perUserSuspension moves cards.suspended_at onto the owner's card_states row, then drops that column.
// Cards the owner has no state row for get a new card state row; existing rows only get suspended_at written, with progress untouched.
func perUserSuspension(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("cards") || !m.HasColumn("cards", "suspended_at") {
		return nil
	}
	var rows []struct {
		CardID      uint64
		OwnerID     uint64
		SuspendedAt time.Time
	}
	if err := tx.Table("cards AS c").
		Select("c.id AS card_id, d.owner_user_id AS owner_id, c.suspended_at AS suspended_at").
		Joins("JOIN notes AS n ON n.id = c.note_id").
		Joins("JOIN decks AS d ON d.id = n.deck_id").
		Where("c.suspended_at IS NOT NULL").
		Scan(&rows).Error; err != nil {
		return fmt.Errorf("per-user suspension: list suspended cards: %w", err)
	}
	for _, r := range rows {
		at := r.SuspendedAt.UTC()
		state := CardState{CardID: r.CardID, UserID: r.OwnerID, State: "new", SuspendedAt: &at}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "card_id"}, {Name: "user_id"}},
			DoUpdates: clause.Assignments(map[string]any{"suspended_at": at}),
		}).Create(&state).Error; err != nil {
			return fmt.Errorf("per-user suspension: card %d: %w", r.CardID, err)
		}
	}
	switch tx.Dialector.Name() {
	case "sqlite":
		return tx.Exec("ALTER TABLE cards DROP COLUMN suspended_at").Error
	case "postgres":
		return tx.Exec("ALTER TABLE cards DROP COLUMN IF EXISTS suspended_at").Error
	default:
		return fmt.Errorf("per-user suspension: unsupported dialect %q", tx.Dialector.Name())
	}
}

// backfillMemberSettings adds one member settings row per grant; existing rows (OnConflict) are left alone.
func backfillMemberSettings(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("deck_grants") || !m.HasTable("deck_member_settings") {
		return nil
	}
	var grants []struct {
		DeckID        uint64
		UserID        uint64
		NewPerDay     int
		ReviewsPerDay int
	}
	if err := tx.Table("deck_grants AS g").
		Select("g.deck_id, g.user_id, d.new_per_day, d.reviews_per_day").
		Joins("JOIN decks AS d ON d.id = g.deck_id").
		Where("d.owner_user_id <> g.user_id").
		Scan(&grants).Error; err != nil {
		return fmt.Errorf("backfill member settings: list grants: %w", err)
	}
	ctx := tx.Statement.Context
	presetByUser := map[uint64]uint64{}
	now := time.Now().UTC()
	for _, g := range grants {
		presetID, ok := presetByUser[g.UserID]
		if !ok {
			initial, err := defaultStudySettings(ctx, tx, g.UserID)
			if err != nil {
				return fmt.Errorf("backfill member settings: user %d: %w", g.UserID, err)
			}
			presetID = initial.PresetID
			presetByUser[g.UserID] = presetID
		}
		row := DeckMemberSetting{DeckID: g.DeckID, UserID: g.UserID, PresetID: presetID,
			NewPerDay: g.NewPerDay, ReviewsPerDay: g.ReviewsPerDay, UpdatedAt: now}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return fmt.Errorf("backfill member settings: deck %d user %d: %w", g.DeckID, g.UserID, err)
		}
	}
	return nil
}

// backfillMediaNotes fills in media_notes from the note fields; existing mapping rows are ignored by OnConflict.
// Rows are read in primary-key batches, so memory use is independent of the note count; notes whose fields fail to parse are skipped (same rule as quota accounting).
func backfillMediaNotes(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("notes") || !m.HasTable("media_notes") {
		return nil
	}
	const batchSize = 500
	var last uint64
	now := time.Now().UTC()
	for {
		var batch []Note
		if err := tx.Unscoped().Select("id", "fields_json").Where("id > ?", last).
			Order("id ASC").Limit(batchSize).Find(&batch).Error; err != nil {
			return fmt.Errorf("backfill media notes: scan notes after id %d: %w", last, err)
		}
		if len(batch) == 0 {
			return nil
		}
		var rows []MediaNote
		for _, n := range batch {
			last = n.ID
			fields, err := ParseFields(n.FieldsJSON)
			if err != nil {
				continue
			}
			for sha := range legacyMediaRefsIn(fields) {
				rows = append(rows, MediaNote{MediaSha: sha, NoteID: n.ID, CreatedAt: now})
			}
		}
		if len(rows) > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&rows, batchSize).Error; err != nil {
				return fmt.Errorf("backfill media notes: insert rows up to note %d: %w", last, err)
			}
		}
	}
}

// The legacy reference scanner below belongs to migration 0002: that backfill reads rows written before the note type
// conversion, where a field value was Markdown and a media reference was written as /media/<sha256> or media/<sha256>.<ext>.
// The current write path scans HTML instead (see media_mapping.go), so this scanner is kept only so a database created
// before the conversion is still backfilled the same way; it is not a second definition of a live rule.

// legacyMediaRefByURLRE matches the old media URL /media/<sha256> written by the Markdown editor.
var legacyMediaRefByURLRE = regexp.MustCompile(`(?:^|[^0-9a-f])/media/([0-9a-f]{64})(?:[^0-9a-f]|$)`)

// legacyMediaRefByShaRE matches the old deck-package form media/<sha256>.<ext>.
var legacyMediaRefByShaRE = regexp.MustCompile(`(?:^|[^0-9a-f])media/([0-9a-f]{64})\.([A-Za-z0-9]+)`)

// legacyMediaRefsIn collects the sha256 references of a pre-conversion field map.
func legacyMediaRefsIn(fields map[string]any) map[string]bool {
	refs := map[string]bool{}
	var scan func(v any)
	scan = func(v any) {
		switch x := v.(type) {
		case string:
			for _, m := range legacyMediaRefByURLRE.FindAllStringSubmatch(x, -1) {
				refs[m[1]] = true
			}
			for _, m := range legacyMediaRefByShaRE.FindAllStringSubmatch(x, -1) {
				refs[m[1]] = true
			}
		case map[string]any:
			for _, child := range x {
				scan(child)
			}
		case []any:
			for _, child := range x {
				scan(child)
			}
		}
	}
	scan(fields)
	return refs
}

// dropDeckVisibility drops the decks.visibility column.
//
// Both databases use a plain DROP COLUMN: the column is not in the primary key and carries no index or constraint, so SQLite (≥3.35) and PostgreSQL
// both support dropping it in place, with no need to rebuild the table the way 0001 does. A DB already in the new shape (AutoMigrate builds decks
// without that column) is skipped here.
func dropDeckVisibility(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("decks") || !m.HasColumn("decks", "visibility") {
		return nil
	}
	var stmt string
	switch tx.Dialector.Name() {
	case "sqlite":
		stmt = "ALTER TABLE decks DROP COLUMN visibility"
	case "postgres":
		stmt = "ALTER TABLE decks DROP COLUMN IF EXISTS visibility"
	default:
		return fmt.Errorf("drop deck visibility migration: unsupported dialect %q", tx.Dialector.Name())
	}
	return tx.Exec(stmt).Error
}

// publicIDTables are the tables that need public_id backfilled, one to one with externally visible entities.
// Tables not exposed externally (sessions, outbox, etc.) are not listed here and carry no public_id column.
// Table names come only from this fixed list and contain no external input, so they are safe to interpolate into SQL.
var publicIDTables = []string{
	"users", "identities", "invites", "presets", "decks",
	"notes", "cards", "reviews", "api_keys", "jobs", "audit_log",
}

// backfillPublicIDs gives a UUIDv7 to every row with an empty public_id in each target table.
// Updating row by row is deliberate: neither database can generate v7 in SQL, and the row counts are not large enough for that to be a bottleneck.
func backfillPublicIDs(tx *gorm.DB) error {
	m := tx.Migrator()
	for _, table := range publicIDTables {
		if !m.HasTable(table) || !m.HasColumn(table, "public_id") {
			continue
		}
		var ids []uint64
		// Rows are fetched with Table (not the model) to bypass the soft-delete scope: soft-deleted notes/cards need ids too.
		if err := tx.Table(table).Where("public_id IS NULL OR public_id = ''").Pluck("id", &ids).Error; err != nil {
			return fmt.Errorf("backfill public ids: scan %s: %w", table, err)
		}
		for _, id := range ids {
			if err := tx.Exec("UPDATE "+table+" SET public_id = ? WHERE id = ?", NewPublicID(), id).Error; err != nil {
				return fmt.Errorf("backfill public ids: update %s id=%d: %w", table, id, err)
			}
		}
	}
	return nil
}

// mediaPrimaryKeySha256 moves the media primary key from an auto-increment id to the content sha256.
//
// The two databases differ: SQLite does not allow DROP COLUMN on a primary key column and can only rebuild the table; PostgreSQL
// does a plain DROP COLUMN (removing the old primary key constraint along with it) and then adds the primary key. A new DB already in the
// target shape (AutoMigrate creates the sha primary key directly, with no id column) is skipped here.
func mediaPrimaryKeySha256(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable("media") {
		return nil
	}
	// no id column means the table is already in the sha primary key shape, so there is nothing to do.
	if !m.HasColumn("media", "id") {
		return nil
	}
	switch tx.Dialector.Name() {
	case "sqlite":
		return rebuildMediaForShaPrimaryKey(tx)
	case "postgres":
		return alterMediaForShaPrimaryKey(tx)
	default:
		return fmt.Errorf("media primary key migration: unsupported dialect %q", tx.Dialector.Name())
	}
}

// rebuildMediaForShaPrimaryKey rebuilds media with 'create new table → copy data → rename', sidestepping SQLite's
// inability to drop a primary key column. The column definitions match the shape GORM generates for that model (in particular created_at is datetime:
// writing it as TEXT would stop the driver scanning it back into time.Time). The column list matches the media model.
func rebuildMediaForShaPrimaryKey(tx *gorm.DB) error {
	stmts := []string{
		`CREATE TABLE media_sha_pk (
			sha256     text PRIMARY KEY,
			rel_path   text NOT NULL,
			mime       text NOT NULL,
			bytes      integer NOT NULL,
			width      integer,
			height     integer,
			created_by integer,
			created_at datetime NOT NULL
		)`,
		`INSERT INTO media_sha_pk (sha256, rel_path, mime, bytes, width, height, created_by, created_at)
			SELECT sha256, rel_path, mime, bytes, width, height, created_by, created_at FROM media`,
		`DROP TABLE media`,
		`ALTER TABLE media_sha_pk RENAME TO media`,
	}
	for _, stmt := range stmts {
		if err := tx.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

// alterMediaForShaPrimaryKey changes the primary key in place on PostgreSQL: drop the id column (the old primary key constraint
// on it is dropped by PG together with the column), drop the sha256 unique index AutoMigrate created, then make sha256 the primary key.
func alterMediaForShaPrimaryKey(tx *gorm.DB) error {
	stmts := []string{
		`ALTER TABLE media DROP COLUMN IF EXISTS id`,
		`DROP INDEX IF EXISTS idx_media_sha256`,
		`ALTER TABLE media ADD PRIMARY KEY (sha256)`,
	}
	for _, stmt := range stmts {
		if err := tx.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

// dayCutoffColumn is used only by explicit DDL; the domain still uses the same User model.
// The incremental-DDL-only shape masks this column so AutoMigrate does not remove NOT NULL/default before the versioned migration.
type dayCutoffColumn struct {
	DayCutoffHour *int `gorm:"column:day_cutoff_hour"`
}

func (dayCutoffColumn) TableName() string { return "users" }

// Used only in incremental DDL, not as a domain model: the remaining user fields still embed the single User definition directly.
type additiveUserSchema struct {
	User
	DayCutoffHour *int `gorm:"column:day_cutoff_hour;-:migration"`
}

func (additiveUserSchema) TableName() string { return "users" }

// nullableDayCutoff only relaxes the column constraint and converts no existing value: the old 0 now explicitly means midnight, and the old 4 stays as it is.
func nullableDayCutoff(tx *gorm.DB) error {
	if !tx.Migrator().HasTable("users") || !tx.Migrator().HasColumn("users", "day_cutoff_hour") {
		return nil
	}
	switch tx.Dialector.Name() {
	case "sqlite":
		// the driver does not keep external indexes/triggers when rebuilding a table, so save them and restore them in the same transaction, so no unique constraint is lost.
		var objects []struct{ SQL string }
		if err := tx.Raw("SELECT sql FROM sqlite_master WHERE tbl_name = ? AND type IN ('index', 'trigger') AND sql IS NOT NULL", "users").Scan(&objects).Error; err != nil {
			return err
		}
		if err := tx.Migrator().AlterColumn(&dayCutoffColumn{}, "DayCutoffHour"); err != nil {
			return err
		}
		for _, object := range objects {
			if err := tx.Exec(object.SQL).Error; err != nil {
				return err
			}
		}
		return nil
	case "postgres":
		if err := tx.Exec("ALTER TABLE users ALTER COLUMN day_cutoff_hour DROP NOT NULL").Error; err != nil {
			return err
		}
		return tx.Exec("ALTER TABLE users ALTER COLUMN day_cutoff_hour DROP DEFAULT").Error
	default:
		return fmt.Errorf("day cutoff migration: unsupported dialect %q", tx.Dialector.Name())
	}
}

// preNoteTypeNotNullNote is the notes shape the first AutoMigrate pass of Sync uses while the stored
// schema version is below 0013. note_type_id is nullable there: a database below 0013 still holds
// notes without a type, and both databases refuse to add a NOT NULL column to a table that already
// holds rows. Migration 0013 fills every note's type in and tightens the column afterwards.
type preNoteTypeNotNullNote struct {
	Note
	NoteTypeID *uint64 `gorm:"column:note_type_id;index" json:"note_type_id,omitempty"`
}

func (preNoteTypeNotNullNote) TableName() string { return "notes" }

// noteTypeNotNullVersion is the version of the migration that makes notes.note_type_id NOT NULL.
// Versions are the position in BuiltinMigrations, and published entries are never reordered, so this
// constant names that migration for the one place that needs to know it: the first AutoMigrate pass.
const noteTypeNotNullVersion = 13

// AutoMigrate makes only additive changes (add table/column/index).
// The model list exists in one place only: AllModels(). This used to merge the two TOTP tables in separately, and two lists necessarily diverge,
// so they were merged back into one.
func AutoMigrate(ctx context.Context, db *gorm.DB) error {
	return autoMigrate(ctx, db, &Note{})
}

// autoMigrate is AutoMigrate with noteModel in place of Note. Sync substitutes the pre-0013 notes
// shape while the database is below noteTypeNotNullVersion; every other caller migrates the real model.
func autoMigrate(ctx context.Context, db *gorm.DB, noteModel any) error {
	models := AllModels()
	for i, model := range models {
		switch model.(type) {
		case *User:
			models[i] = &additiveUserSchema{}
		case *Note:
			models[i] = noteModel
		}
	}
	if err := db.WithContext(ctx).AutoMigrate(models...); err != nil {
		return fmt.Errorf("auto migrate: %w", err)
	}
	// Adding nullable columns on a new DB is additive; constraints on old columns can only be handled by the explicit migration 0002.
	if !db.Migrator().HasColumn("users", "day_cutoff_hour") {
		if err := db.WithContext(ctx).Migrator().AddColumn(&dayCutoffColumn{}, "DayCutoffHour"); err != nil {
			return fmt.Errorf("add nullable day cutoff: %w", err)
		}
	}
	return nil
}

// Sync first runs the additive AutoMigrate, then applies the registered destructive migrations by schema version, returning the number of migrations run this time.
func Sync(ctx context.Context, db *gorm.DB, migrations []Migration) (int, error) {
	version, err := storedVersion(ctx, db)
	if err != nil {
		return 0, err
	}
	// While the database is below 0013 the notes table holds rows without a note type, so the first
	// pass must not add note_type_id as NOT NULL. From 0013 on the column already carries its
	// constraint and the real model applies; a nullable column there is repaired by migration 0016.
	noteModel := any(&Note{})
	if version < noteTypeNotNullVersion {
		noteModel = &preNoteTypeNotNullNote{}
	}
	if err := autoMigrate(ctx, db, noteModel); err != nil {
		return 0, err
	}
	applied, err := Apply(ctx, db, migrations)
	if err != nil || applied == 0 {
		return applied, err
	}
	// An explicit migration may have rebuilt a table (for example 0001 rebuilds media on SQLite from a fixed column list),
	// dropping the new columns the first AutoMigrate had just added; a second additive pass adds them back,
	// otherwise those columns would not exist until the next start.
	if err := AutoMigrate(ctx, db); err != nil {
		return applied, err
	}
	return applied, nil
}

// storedVersion returns the applied schema version; a database with no schema_version table yet is version 0.
// CurrentVersion alone cannot answer that: it queries the table, which does not exist before the first migration.
func storedVersion(ctx context.Context, db *gorm.DB) (int, error) {
	if !db.Migrator().HasTable(&SchemaVersion{}) {
		return 0, nil
	}
	return CurrentVersion(ctx, db)
}

// Apply validates the migration list and runs the entries not yet applied. Each migration commits together with its version number in one transaction,
// so a successful migration can never end up in the state of \"ran, but the version was not recorded\". Each such transaction also holds a
// database-level lock and re-reads the version inside it, so two processes starting against the same database cannot both run one step.
func Apply(ctx context.Context, db *gorm.DB, migrations []Migration) (int, error) {
	seen := make(map[string]int, len(migrations))
	for i, m := range migrations {
		if strings.TrimSpace(m.Name) == "" {
			return 0, fmt.Errorf("migration at index %d has no name: destructive changes must be named and registered", i)
		}
		if m.Up == nil {
			return 0, fmt.Errorf("migration %q has no Up function", m.Name)
		}
		if prev, dup := seen[m.Name]; dup {
			return 0, fmt.Errorf("duplicate migration name %q at index %d and %d", m.Name, prev, i)
		}
		seen[m.Name] = i
	}
	if err := db.WithContext(ctx).AutoMigrate(&SchemaVersion{}); err != nil {
		return 0, fmt.Errorf("auto migrate schema_version: %w", err)
	}
	current, err := CurrentVersion(ctx, db)
	if err != nil {
		return 0, err
	}
	applied := 0
	for i, m := range migrations {
		version := i + 1
		// The value read before the loop can only lag behind: another process may have applied steps since it
		// was read, never removed them. A step that value puts behind us is therefore safe to skip; every step
		// it says is due is re-checked below.
		if version <= current {
			continue
		}
		reached := version
		ran := false
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := lockMigrationStep(tx); err != nil {
				return err
			}
			// Re-read under the lock: the value read before the transaction may belong to another process's
			// schema state, and running Up against that state applies the step twice (see lockMigrationStep).
			stored, err := CurrentVersion(ctx, tx)
			if err != nil {
				return err
			}
			if version <= stored {
				reached = stored
				return nil
			}
			if err := m.Up(tx); err != nil {
				return fmt.Errorf("migration %q failed: %w", m.Name, err)
			}
			if err := setVersion(tx, version); err != nil {
				return err
			}
			ran = true
			return nil
		})
		if err != nil {
			return applied, err
		}
		current = reached
		if ran {
			applied++
		}
	}
	return applied, nil
}

// migrationLockKey is the key of the PostgreSQL transaction-level advisory lock that serialises migration
// steps across processes; any fixed value that does not collide with the admin gate.
// The explicit int64 type keeps the constant representable as a query argument when the binary is built for a 32-bit target.
const migrationLockKey int64 = 7_301_942_119

// lockMigrationStep takes the migration lock for the current transaction, so the version re-read, the step's
// Up and the version write cannot interleave with another process running the same step.
//
// Mutual exclusion is per driver: PostgreSQL uses a transaction-level advisory lock (released automatically on
// commit or rollback); SQLite serialises writers through its database write lock, and store.Open caps the pool
// at one connection, so the whole transaction owns the only writer.
func lockMigrationStep(tx *gorm.DB) error {
	if tx.Dialector.Name() != "postgres" {
		return nil
	}
	if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", migrationLockKey).Error; err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	return nil
}

// CurrentVersion returns the applied schema version; 0 when there is no record at all.
func CurrentVersion(ctx context.Context, db *gorm.DB) (int, error) {
	var row SchemaVersion
	err := db.WithContext(ctx).Where("id = ?", 1).Take(&row).Error
	if err == gorm.ErrRecordNotFound {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return row.Version, nil
}

// setVersion writes the single-row version table with Save, and both databases generate the correct upsert.
func setVersion(tx *gorm.DB, version int) error {
	row := SchemaVersion{ID: 1, Version: version, UpdatedAt: time.Now().UTC()}
	if err := tx.Save(&row).Error; err != nil {
		return fmt.Errorf("write schema version: %w", err)
	}
	return nil
}
