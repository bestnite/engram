# ARCHITECTURE.md — How engram is built

This file is a map of the current code: the processes, the packages, and how a request or a
review travels through them. It changes whenever the structure changes. The rules for changing
the repository live in `AGENTS.md`; the task backlog and the release ledger live in `ROADMAP.md`.

The code decides. If this file and the code disagree, the code is right and this file is stale:
fix this file in the same change that notices the disagreement.

---

## 1. Shape of the system

- **One Go binary.** `cmd/engram` is the only entry point. Its subcommands are `serve`,
  `schema`, `check-migration`, `export`, `import`, and `version`. Every dependency is constructed and wired by hand
  in `cmd/engram/main.go`; there is no dependency-injection framework.
- **One single-page frontend.** `frontend/` is a Svelte 5 application built by Vite into
  `frontend/dist`. `frontend/embed.go` embeds that directory into the binary with `go:embed`, and
  `internal/web` serves it. The build output is gitignored, so it must be built before the Go
  build (see `AGENTS.md` section 4).
- **Two databases, one model set.** GORM talks to PostgreSQL (the default deployment) or SQLite
  (single node and development). `AutoMigrate` covers additive changes; anything else is an
  explicit versioned migration in `internal/store/migrate.go`.
- **One subprocess.** FSRS parameter optimisation runs the Rust adapter in `tools/optimizer` as a
  child process, started by `internal/jobs`. The optimiser algorithm never enters the Go code.

## 2. Repository layout

```
engram/
├── AGENTS.md                 # rules for changing the repository
├── ARCHITECTURE.md           # this file: the current structure
├── ROADMAP.md                # task backlog and release ledger
├── CONTRIBUTING.md           # guide for external contributors
├── README.md / README.zh.md  # English is the primary document; Chinese is parallel
├── cmd/engram/               # the binary: subcommands and explicit wiring
├── internal/                 # all Go packages (section 3)
├── frontend/                 # Svelte 5 SPA, its tests, and embed.go
├── schema/                   # JSON Schemas for note import and bulk notes, plus one example of each
├── tools/optimizer/          # Rust FSRS optimiser adapter
├── tools/anki-oracle/        # Python oracle that generates the Anki reference fixtures
├── Dockerfile, Dockerfile.release, docker-compose.yaml
└── go.mod                    # Go module definition
```

There is no top-level `test/` directory. Integration tests live beside the code as
`internal/<package>/*_test.go`; frontend tests live in `frontend/src/tests/`.

## 3. Go packages

| Package | Responsibility |
|---|---|
| `internal/config` | Startup configuration. Precedence is environment variable, then the `settings` table, then the built-in default; every accessor can report which source won. |
| `internal/store` | GORM models (`AllModels` in `models.go`) and the concrete stores that wrap database access, including deck package import and export. The import entry point caps and spools the accepted body to one temporary file, removed on every path, and decodes the `.apkg` archive with `internal/anki`; `anki_import.go` maps its deck, note types, notes, cards and media. The `.apkg` import hashes each streamed media entry once and writes every new media file into the content-addressed store before the import's database transaction opens, so memory does not grow with media and a package that decompresses to gigabytes never holds the database write lock while bytes are copied; the transaction writes rows only, and a failed transaction or a dry run removes exactly the files that import created and keeps every file that was there before. The caps are settings: `package_max_bytes` (accepted body, default 2 GiB), `package_max_entries` (zip entries, default 100 000), `package_max_unpacked_bytes` (decompressed total, default 4 GiB) and `package_max_concurrent_imports` (package imports running at once in one server process, default 2), each resolved as environment variable, then settings table, then default. `MediaStore.Put` is the single content-addressed media write (`<sha256[:2]>/<sha256>.<ext>`, temp file + rename, dedup-hit rules) used by both upload and import. `NoteStore` is the one note write path: it resolves the note type, converts the payload field map to field-id keyed HTML, derives `search_text` from the searchable fields' plain text, regenerates the note's cards, and rebuilds the media mapping. `migrate_markdown.go` holds the temporary goldmark step the note type migration needs. |
| `internal/answer` | The answer-control registry and one file per control: the input markup a card face shows at its type placeholder, the result breakdown on the back, the four field-value parses, and the grading rules with their `grade_detail_json` shape. A control declares the roles its answer spec binds and registers itself, so the registry needs no change when one is added. It also owns the score-to-rating mapping a preset stores. |
| `internal/anki` | Reader and writer for Anki's `.apkg` layouts. As a reader it handles legacy `collection.anki2`/`collection.anki21` (schema 11, note types and decks as JSON) and modern `collection.anki21b` (zstd collection and media table, schema 18, protobuf configurations decoded by field number): it reads the zip through a `ReaderAt`, streams the collection into a temporary file, and returns one model of note types, decks, notes, cards and media in which each media entry is a name, a declared size and an opener for its decompressed stream rather than a byte slice. It enforces the configured entry and total caps plus a constant 512 MiB per-entry cap, and rejects unsafe entry names. As a writer (`write.go`) it builds a schema-11 `collection.anki21` through the pure-Go `github.com/glebarez/sqlite` driver and adds the `meta` (`\x08\x02`), `media` index and numbered media entries; the output is deterministic, and the store maps deck rows onto its model. It imports no internal package, so the store can map its model without a cycle. |
| `internal/notetype` | The note type data model, validation and the definitions of Anki's stock note types and engram's ten stock note types, plus the template engine that renders one side of a card (template syntax and special fields, the built-in filters, the cloze and image-occlusion markup), card generation (which cards a note requires and which stored cards are now empty), the audio/TTS, LaTeX and plain-text transforms, and type-in answer comparison. |
| `internal/reviewday` | Leaf package with the single definition of a user's review day: timezone resolution (unknown names fall back to UTC), the day cutoff hour, the review-day boundaries, and the `YYYY-MM-DD` day string written to `reviews.review_day`. Grading, burying, budgets, statistics, reminders and digests all read it. |
| `internal/schedule` | The go-fsrs wrapper: card state machine, queue builder, daily budgets, review submission, and undo. |
| `internal/auth` | Local accounts, password hashing, sessions, CSRF, TOTP, OIDC, API keys, roles, and deck access checks. |
| `internal/geoip` | Leaf package that reads a local MaxMind GeoLite2-City MMDB and resolves public client IPs to a localized display location. Lookups are optional presentation enrichment: an empty or unreadable database yields no location, and the reader reloads when the file's modification time or size changes. |
| `internal/api` | `/api/v1` REST handlers, their authentication and rate-limit middleware, the service layer (`service.go` and the methods on `API`) that REST and MCP share, and the shared direct media upload service (validation, quota check, storage, audit and single-use upload tickets) that the web upload routes and REST entries both call. |
| `internal/mcp` | The built-in MCP server at `/mcp` (streamable HTTP). It accepts API keys only, and every tool calls an `internal/api` service method. |
| `internal/web` | The gin router: security headers, session and locale middleware, the session-and-CSRF JSON endpoints the SPA uses (including the security page's active-session list and revoke actions), the admin API (including the test-account toggle), media proxying, the SPA shell, and the not-found fallback. It mounts `internal/api` and `internal/mcp`. |
| `internal/media` | Local media storage around `store.MediaStore.Put`: streaming and validating uploads, serving files, and reclaiming orphans. |
| `internal/mediatype` | Leaf package with the media classification (image, audio, video, font, script, style, other) and the mime-to-extension table shared by `internal/media` and `internal/store`. |
| `internal/texmath` | The single rule for locating TeX math, shared by `internal/mailstyle` and the store's migration Markdown step. |
| `internal/i18n` | Server-side translation catalogs (`internal/i18n/locales/*.yaml`), request language resolution, and the localiser placed in the request context. |
| `internal/mail` | Mail templates (built-in HTML defaults and admin overrides share one renderer), the fixed inline-styled HTML shell, the outbox, SMTP transport, and the delivery worker with backoff retry. `Mailer` is the single send path: it checks SMTP and the recipient's preference (including the test-account suppression of class-A security mail), resolves the site name and template, adds the footer and the unsubscribe link, and enqueues. The web layer builds the process's one `Mailer` and the reminder and digest workers receive it from `cmd/engram`. Rendering is four steps: placeholders become salted tokens, tokens become HTML-escaped values, the plain-text part comes from `notetype.PlainText`, and the fixed shell is applied. Nothing is sanitised and no Markdown is parsed at send time: administrators write HTML/CSS, and the built-in bodies carry the inline styles. |
| `internal/mailstyle` | Leaf package holding the inline style map of a mail body and the one Markdown-to-HTML conversion used by the store's template migration. The built-in bodies and the migration read the same styles, so a converted custom template keeps the delivered look. |
| `internal/reminder` | Worker that emails users who have new or due review cards available in their study queue. |
| `internal/digest` | Worker that sends the weekly digest email. |
| `internal/retention` | Two workers: one deletes expired sessions, used or expired action tokens, expired invites, deck share invites, old login fingerprints and periodic history rows older than 30 days; the other reclaims orphaned media. |
| `internal/worker` | The shared start, stop, and tick loop used by the periodic workers, the summary and in-memory status of each worker's latest round, the manual trigger, and the `Registry` the admin jobs page reads. |
| `internal/jobs` | Single-concurrency background jobs persisted in the `jobs` table; runs the optimiser subprocess with timeout and progress capture, and writes the periodic rounds the registry records into the same table. |
| `internal/urlfetch` | Guarded HTTPS download used to import a deck package from a URL. |
| `internal/pgtest` | Test helper that gives each test its own PostgreSQL schema when `TEST_PG_DSN` is set. |

### Dependency direction

Imports between internal packages, as reported by `go list`:

```
cmd/engram → web, api, mcp, auth, config, digest, geoip, i18n, jobs, mail, media, reminder, retention, store, worker
web        → answer, api, mcp, auth, config, geoip, i18n, jobs, mail, media, mediatype, notetype, reminder, reviewday, schedule, store, worker
mcp        → api, store
api        → answer, auth, media, notetype, retention, reviewday, schedule, store, urlfetch
digest     → i18n, mail, reminder, reviewday, schedule, store, worker
reminder   → i18n, mail, reviewday, schedule, store, worker
jobs       → schedule, store, worker
mail       → config, mailstyle, notetype, store, worker
mailstyle  → texmath
schedule   → reviewday, store
auth       → store
media      → mediatype, store
store      → anki, answer, mailstyle, mediatype, notetype, reviewday, texmath
answer     → notetype
retention  → worker
anki, config, geoip, i18n, mediatype, notetype, reviewday, texmath, urlfetch, worker, pgtest → (no internal imports)
```

Regenerate it with
`go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./internal/... ./cmd/...` when packages
change, keeping for each row only the imports under `git.nite07.com/nite/engram/internal/` (this
table lists the internal packages; the `frontend` package `internal/web` embeds is not one of them).

## 4. Request paths

- **Browser (SPA).** The browser authenticates with a session cookie. Writes carry a CSRF token
  bound to the session. Pages are client-side routes served by the SPA shell; data comes from JSON
  endpoints registered by `internal/web` and from `/api/v1`.
- **Card frame.** `GET /card-frame/<build-version>` serves the review iframe document
  (`internal/web/card_frame.go`). The version segment only busts the iframe cache and is otherwise
  ignored. The route replaces the site headers with the frame's own sandbox CSP, sends
  `Referrer-Policy: no-referrer`, and drops `X-Frame-Options`; the parent page embeds the document
  in a sandboxed iframe and communicates with it only through `postMessage`. The CSP
  (`cardFrameCSP`) sets the content policy for card faces: a face may run inline and evaluated
  script and inline styles, and may load https images, audio, video and fonts as well as same-origin
  media from `/fm/`. External scripts and external stylesheets are blocked, `fetch`, XHR and
  WebSocket connections may reach only `/fm/`, and forms cannot submit. The iframe element carries `sandbox="allow-scripts"`
  and `allow="autoplay"`, and the site-wide `Permissions-Policy` grants `autoplay=(self)` for it.
- **Editing frame.** `GET /edit-frame/<build-version>` serves the note editor's rich-text iframe
  document (`internal/web/edit_frame.go`). It carries the card frame's sandbox isolation, headers and
  every CSP directive except `script-src`, which names only the origin: the runtime is a same-origin
  module, and the field value is written with `innerHTML`, so an inline event handler attribute in a
  shared deck's field must stay inert. The parent page sends the field HTML and the toolbar commands
  with `postMessage` and receives `change`, `height` and upload requests. Every field load also
  carries the deck's frame media base, which the frame writes as its `<base href>` so stored media
  names load through `/fm/` like a card face; the note editor reads it from
  `GET /api/v1/decks/:id/frame-media-base` (editor role). An upload through `/decks/:id/media`
  registers the file's deck name `<sha256>.<ext>` and returns it as `name`, and the editor inserts
  that name, so an uploaded image shows in the frame before the note is saved. The same toolbar
  inserts an already stored medium: its picker lists `GET /api/v1/media` with the deck, media-class,
  reference-state and name filters, and `POST /api/v1/decks/:id/media/names` (editor role, CSRF)
  registers the canonical deck name for the chosen bytes, so the frame shows the medium before the
  note is saved instead of uploading the bytes again.
- **Frame media.** `GET /fm/<token>/<name>` (`internal/web/frame_media.go`) serves media to the
  sandboxed frame, which has no session cookie. The token is an HMAC over `(user_id, deck_id,
  expiry)`; its key lives in the encrypted settings channel under `frame_media_key` and is
  created on first use. Each request checks the signature, the expiry, the token user's current
  status, the user's current read access to the token's deck and a `media_names` row for that deck
  and name; every failure is the same bare 404. Tokens live six hours. A field stores media by
  deck-scoped file name (`<sha256>.<ext>`), which is what the frame resolves against `media_base`
  (`/fm/<token>/`), the document's `<base href>`. Every stored medium is served with
  `Content-Security-Policy: sandbox` and as an attachment unless it is image, audio or video. A
  card-face response to a request without the `X-Engram-Frame: 1` header rewrites those names into
  the absolute `/media/<sha256>` URLs the SPA needs, because the SPA has no base element. The
  self-hosted MathJax script is referenced by its content-hashed
  `/static/v/<hash>/js/mathjax/tex-chtml-full.js` URL, and its CHTML web fonts are served from the
  stable `/static/mathjax/` path because a font request cannot carry the script's hash; that tree is
  public and sends `Access-Control-Allow-Origin: *`, because the sandboxed frame has an opaque
  origin.
- **Card view.** A card-face response carries one `{html, css, body_class, side, media_base, av_tags, autoplay}`
  object per side (`front` and `back`), plus the card's template `ordinal`. The HTML is the note
  type's template rendered against the note's field values. The back side substitutes the answer
  control's breakdown for the `[[type:...]]` marker once a graded answer result exists. A
  frame-output request (`X-Engram-Frame: 1`) substitutes the control's `RenderFront` input markup
  for the same marker on the front, so the frame draws the control and posts its value; every
  other request strips the marker. The frame-output HTML replaces every `[sound:]` and
  `[anki:tts]` tag with an `[anki:play:<side>:<n>]` marker and carries the tag list in `av_tags`;
  the answer face is rendered with the already-extracted question in place of `{{FrontSide}}`, so
  its tag list separates the question's tags from the tags the answer adds. `autoplay` is the
  deck's setting, read by the frame to start a face's own tags. A due card also carries
  `answer_control` (the template's answer control name, null when the template has none),
  `machine_graded` (the rule the submit path applies) and `field_order` (the note type's field ids
  in config order). The review page chooses the self-rated, essay or machine-graded flow from the
  first two, so a note type with any stored template answers the same way, and its plain-text
  fallback lists the field values in `field_order` when a face fails to load. A note write and
  every note response use the note-type payload: `note_type` plus `fields` keyed by field name
  with HTML values, and no card-kind vocabulary.
- **Note write and review.** `NoteStore.Save` resolves the note type (deck and note type id),
  rejects a field name the config does not declare and names it, converts the payload values to
  HTML keyed by field id, normalises `/media/<sha256>` and `[sound:<sha256>]` into deck media
  names `<sha256>.<ext>` and registers them in `media_names`, recomputes `search_text` from the
  plain text of every field not marked `exclude_from_search`, regenerates the cards with
  `notetype.GenerateCards` (existing cards keep their rows and progress; a note write adds the
  generated cards and restores a soft-deleted one, but soft-deletes none, so a card whose front
  became empty stays until the explicit empty-card cleanup), and rebuilds the `media_notes`
  mapping from the `src`, `href`, `[sound:]` and CSS `url()` references of the field HTML.
  Submitting a review resolves the card's template answer spec: a grading control decodes the
  submitted answer, grades it, and maps its score through the preset's mapping; a template with no
  spec, or the self-assessed short answer control, takes the four-grade self-assessment. A
  self-graded template refuses a machine answer, and a stale `expected_version` is `409`.
- **Review page requests.** The review page writes through the session-and-CSRF endpoints
  `POST /api/v1/review/answer`, `/grade`, `/bury`, `/suspend` and `/undo`, which call the
  `internal/api` service methods. An action response reports the same-scope queue through
  `queue_size`, `new_remaining` and `remaining`, and carries a card to show in `cards`;
  `/review/grade` with the `reveal` action writes nothing and returns the revealed face instead.
  `queue_size` counts the complete queue the server builds for the same decks and tags after the
  action, `new_remaining` counts the never-studied cards in that queue, and `remaining` carries
  the same number as `queue_size` for callers written before the split. `queue_size` and
  `new_remaining` are bounded at 500 cards, which is also the largest `limit`
  `GET /api/v1/review/due` accepts, so a longer queue is counted up to that bound.
  `cards` holds at most one card: for `answer`, `grade`, `bury` and `suspend` it is the queue's
  next card; for `undo` it is the undone card rather than the queue head, and `undone_card_id`
  names the same card; the undone card is not necessarily first by `due_at`. Undo restores the
  state and due time the card had before the grade, so the restored card can be absent from the
  due queue; the response then still carries that card on its own, and the counts keep counting
  the queue without it. When the server cannot read that card, the response leaves it out and
  `undone_card_id` still names it. `rendered_card` carries the `front` and `back` faces of the
  card in `cards[0]`, plus `card_id`, `ordinal`, `type_in`, `answer_includes_question` and
  `edit_href`, rendered by the same path as `POST /api/v1/review/render`; it is present only when
  `cards` holds a card and the render succeeded. A render failure is logged and leaves
  `rendered_card` out without failing the action, and the client then requests the faces from
  `POST /api/v1/review/render`. The complete queue those counts describe is available only from
  `GET /api/v1/review/due` with `limit=500`; an action response carries no more than one card.
  `GET /api/v1/review/start` opens a session in one request: the same queue fields as an action
  response plus the `rendered_card` of the head card, composed from the same service read and the
  same render path. The page uses it for its opening read, so the card it is about to show costs no
  second round trip.
- **REST clients.** `/api/v1` (`internal/api`) accepts either the session channel or a bearer API
  key. An API key carries scopes, and each route declares the scope it requires. A note is sent and
  received as `{"note_type": "<public id>", "fields": {"<field name>": "<HTML>"}}`; the server
  resolves the note type and maps field names to field ids. Note types are managed per deck at
  `GET|POST /decks/:id/note-types` and `GET|PATCH|DELETE /decks/:id/note-types/:type_id`; an update
  names the version it read and a stale version is `409`, and a delete is refused while a note still
  uses the type. A reader may list and read note types but only an editor may change them. A create
  may send `stock_id` instead of a config; `GET /note-type-stocks` lists the source-prefixed ids of
  engram's ten stock definitions, the four common templates and the two Anki definitions engram has
  no equivalent for (an optional-reverse basic and image occlusion), and the server builds the config
  from the chosen definition. Anki's other four definitions are not listed, because engram's own
  basic, both-directions, typed and cloze definitions cover the same study shapes; they stay in
  `notetype`, where a package import still names them. `GET /answer-controls` lists the registered controls and their roles with the names,
  parses and translation label keys of both, so a client builds a localised answer spec without a
  second hard-coded list. `GET /api/v1/media` lists the caller's readable media with keyset paging
  and the `deck`, `class`, `state` and `q` filters; each item carries the names and decks visible to
  the caller, the reclamation state and the cleanup time when the collector has stamped it.
  `POST /api/v1/media` (write scope) uploads one multipart file (field `file`) through the shared
  media upload service and returns `{sha256, mime, bytes, url}`. `POST /api/v1/media/uploads` (write
  scope) issues a single-use 15-minute upload ticket; `PUT /api/v1/media/uploads/:token` sends the
  raw bytes with the ticket as its credential, re-checks the issuing account and API key, and
  returns the same metadata. The web upload routes call the same upload service.
  `GET /api/v1/reviews` lists the caller's own review log newest first with keyset paging through
  `cursor` and `next_cursor`, optional `day` (`YYYY-MM-DD`, or `today` resolved from the caller's
  timezone and day cutoff), `deck` and `rating` (1-4) filters; the MCP tool `get_review_history`
  calls the same service. Only reviews of live cards in decks the caller can currently read are
  returned; each item carries the rating, timestamps and the card's fields, tags, template and
  field order. The lifetime counts in `get_stats` still cover deleted content and revoked grants,
  so those counts can exceed the rows this list returns. `POST /api/v1/reviews/undo` takes
  `card_id` and `expected_version` and undoes the caller's last grade on that card: it deletes
  that review row, restores the card state from before the grade, writes one `review.undo`
  audit row, and returns `card_id`, `state`, `due_at`, the incremented `version` and `stability`.
  `PATCH /api/v1/decks/:id/study-settings`
  changes the caller's own daily `new_per_day` and `reviews_per_day` limits on a deck (any member
  affects only themselves; 0 means unlimited, omitted fields stay unchanged).
- **MCP clients.** `/mcp` (`internal/mcp`) accepts API keys only and re-resolves the identity on
  every request. Note type tools list stocks and answer controls, list and read a deck's types,
  create, update, delete and change types, and list or clean up empty cards. `create_notes`
  and `update_note` take `note_type` and send field values as an HTML map. `create_import_upload`
  and `create_media_upload` issue the deck-package and media upload tickets from the same service
  methods as REST, returning an absolute URL when `base_url` is set and a site-relative path
  otherwise. `undo_review` takes
  `card_id` and `expected_version` and calls the same service as REST `POST /api/v1/reviews/undo`.
  `update_deck_settings`
  changes the caller's own daily study limits on a deck, the same operation as REST
  `PATCH /api/v1/decks/:id/study-settings`. `set_card_suspended`
  and `set_note_suspended` (scope `review`) mirror REST card and note suspension for the caller only.
  Deck note listing (`GET /decks/:id/notes` and MCP `search_notes`) accepts `status` `active`
  (the default), `deleted`, `all` or `suspended` (live notes with at least one undeleted card
  the caller suspended); any other value is `400 invalid_request`.
- **One business layer.** A REST handler and the MCP tool for the same operation call the same
  `internal/api` service method, so validation and results cannot drift between transports.
  Service errors (`ServiceError`) carry an HTTP status, a stable English `code`, and a message.
- **Package import entries.** The multipart upload, the direct-link import and the upload-ticket
  import each take one slot from a single per-process gate before they read or download the
  package body, and `import_deck` takes one for a package document. The CLI `import` subcommand
  takes none. When no slot is free the request is refused at once with `429 deck_import_busy` and
  nothing is read or spooled; the message names `package_max_concurrent_imports`. The slot is
  released by `defer` on every path, a panic included.

## 5. Data model

- **Content and progress are separate.** `notes` and `cards` hold content. Per-user scheduling
  state lives in `card_states`, keyed `(card_id, user_id)`. A shared deck therefore never mixes
  two users' progress.
- **Review log.** `reviews` records every rating with the full before-and-after state. It is the
  input to parameter optimisation. Undoing a review deletes that one row and writes a
  `review.undo` audit row.
- **Decks and sharing.** A deck has an owner. Grants give other users a role on the deck. Each
  member chooses their own preset and study settings for a shared deck.
- **Deck pause.** A user pauses a deck for themselves in `deck_pauses`, keyed `(deck_id, user_id)`;
  the owner and every member decide alone, and no `decks` column is involved. Visibility and
  the default study scope are two predicates in `internal/store`: the visibility query (owned or
  granted) decides what a user can see, and the active-deck query (visible minus paused) decides what
  is studied when no deck is named — the whole-library queue, the "due now" number, and the unfiltered
  due forecast.
- **Presets.** A preset holds the FSRS weights, desired retention, learning and relearning
  steps, and fuzz switch that the scheduler for a deck uses.
- **Note types.** `note_types` holds a deck-scoped note type: `name`, `config_json` and a `version`
  optimistic lock. `config_json` is TEXT holding `internal/notetype.Config` (kind, fields,
  templates, CSS, LaTeX and Anki origin); the store marshals and unmarshals it, so both databases
  see the same string. The name and config are validated before a write, and an update names the
  version it read and increments it, so a stale writer gets `ErrVersionConflict` instead of
  overwriting a newer edit. A note type still used by a live note cannot be deleted
  (`ErrNoteTypeInUse`). A type whose notes are all soft-deleted is deleted only when the request
  carries `confirm_purge=true`: that hard-deletes those notes, their cards, `card_states` and
  `media_notes` rows through the deck deletion's own note cascade, while the `reviews` rows stay.
- **Notes and note types.** `notes` carries `note_type_id`, `fields_json`, `source_url` and
  `extra_json`, and no kind column: every read and write path works through the note type.
  `fields_json` maps a field id to that field's HTML value, and `search_text` is derived from the
  plain text of the fields not marked `exclude_from_search`. Migration 0012 creates one engram
  stock note type per (deck, kind) and rewrites every note's field values from Markdown to HTML,
  moving `source_url` and `extra` to their columns; migration 0013 makes `note_type_id` NOT NULL
  and drops `notes.kind`, and migration 0016 repeats the NOT NULL change for a database whose
  column AutoMigrate had loosened again. The model declares `note_type_id` NOT NULL; the first
  additive pass of `Sync` migrates a database below 0013 through a nullable copy of the notes
  shape, and the write path rejects a note that names no type.
  `cmd/engram check-migration` runs the same read-only pre-flight check migration 0012
  enforces and reports blocking and warning notes without writing. `source_url` and `extra_json`
  are nullable TEXT.
- **Field values are HTML.** A field value is an HTML string; nothing else is stored. The note
  write path takes that shape: `fields` maps a field name to an HTML string. A write also accepts
  an array, boolean or number and stores its text form, so an older client that still sends a
  typed value is not rejected; every note response returns each field's stored HTML string
  unchanged, keyed by field id, so an editor round-trips content without interpreting it. Anki
  `.apkg` is the only deck package format for import and export. It does not carry a note's
  `external_ref`, `extra` or `source_url`: Anki drops `notes.data` on import, so it cannot
  preserve these values through an Anki round trip.
- **Cloze answers.** `cloze_blanks` grades against each deletion's canonical text and optional
  literal alternatives in the exact-name `engram_meta` note field. Every note type whose template
  uses `cloze_blanks` carries that field automatically: the store adds it on create, update, copy
  and package import, and migration `0022` adds it to stored types. It is JSON, is excluded from
  card generation, media processing and search, cannot be referenced by a template, cannot be
  renamed or removed through the note-type API, and no answer spec may bind a role to it. Other
  `engram_` fields remain ordinary content. `|` and `\alt` remain ordinary cloze content; the
  `list` control keeps its own `|` alternative rule. A deck package carries the field and its
  values unless `include_engram_meta` is off; with it off the exported note type and notes contain
  neither, and re-importing into engram adds the field back empty.
- **Cards and subdecks.** `cards.deck_path` is a nullable TEXT path relative to the imported root
  deck (for example `Lesson 1::Verbs`); a card without it sits directly in the note's deck. A
  subdeck is stored only as this path and never as a deck row.
- **Deck-scoped media names.** `media_names` maps a deck-scoped file name to the content-addressed
  `sha256`, so a field or template can refer to media by name the way Anki does. `(deck_id, name)`
  is the primary key, which puts the uniqueness in the schema, and names are stored
  NFC-normalised. An upsert (`clause.OnConflict`) repoints a name to new content instead of adding
  a row. A field or template refers to media in four forms: an `src` attribute, an `href`
  attribute, a `[sound:name]` tag, and a CSS `url(name)`. A name that already carries the sha
  (`<sha256>.<ext>`, the form the migration writes) needs no lookup; any other name resolves
  through `media_names` for the note's deck.
- **Note type media references.** `media_note_types` records which `_`-prefixed media names a note
  type's templates and CSS refer to, keyed by `(note_type_id, media_name)`. The set is derived
  data, replaced as a whole, and exists for media garbage collection; the read side no longer
  consults it. It is written on create, update and package import, cleared when the type is
  deleted, and backfilled by migration 0015.
- **Audit.** Security-relevant and settings-changing actions append rows to the audit log; the
  action names are constants in `internal/store/audit.go`.

## 6. Scheduling

- `internal/schedule` builds a go-fsrs scheduler per deck from the member's effective preset.
- **Card predicates.** `internal/store/card_scope.go` is the only definition of which cards a user can
  study (live and not suspended), which are due (learning or review state with `due_at` reached) and
  which are new (no state row, or state new; a buried new card is still new, never due). The queue,
  the deck list counts, deck progress, the due forecast, the health page and the reminder prefilter
  all build on it.
- **Available study counts.** The home summary (REST and MCP), daily reminder and weekly digest sum
  the New and Review halves of `QueueBuilder.DeckCounts` over active decks separately. New counts
  cards available for first learning; Review counts due learning, relearning and review cards.
  `QueueBuilder.DueNow` remains the Review-only sum. Both halves respect the current daily allowances.
  The stats page's per-deck table also reads `DeckCounts`, so these surfaces agree with `/review`.
- **Completed study counts.** A rating with `state_before = 0` counts as new learning. Every other
  rating counts as review, including learning and relearning steps. The home summary exposes disjoint
  daily and historical counts. Statistics that retain combined ratings are labeled as study totals,
  not review totals. The review log and FSRS state transitions remain unchanged.
- **Queue.** The queue builder selects due reviews and new cards for one or more decks and a tag
  filter, for the user's current review day. With no deck named it covers the user's active decks
  (`DeckStore.ActiveIDs`), so a paused deck only enters the queue when it is named.
- **Daily budgets.** `deckBudget` in `internal/schedule/queue.go` is the only implementation of
  the per-deck daily new and review limits. The review queue, the deck list counts, and the deck
  settings page all call it, so the three numbers always agree.
- **Daily limits are goals, not caps.** After the daily new-card goal is met, a user can add
  another batch of new cards to one deck for the current review day. The extra amount is stored
  per deck, per user, per review day in `deck_daily_extras`, and `deckBudget` adds it to the new
  card limit. It expires with the review day. Review days themselves come from `internal/reviewday`. REST (`/api/v1/decks/:id/extra-new`) and MCP
  (`add_extra_new_cards`) share one service method.
- **Deck progress.** `DeckProgress` in `internal/schedule/deck_progress.go` counts, per deck and
  per user, the cards studied and the new cards left, independent of the daily budgets. The new
  cards left are `store.UserNewCards`, the queue's own definition. A suspended new card is not counted as
  left; a suspended studied card still counts as studied. The SPA reads both numbers from the
  session-only `/api/v1/decks/queue-counts`, next to the daily budget counts.
- **Interval preview.** The review screen shows the next interval for each rating. The preview
  uses a scheduler with fuzz disabled, because go-fsrs seeds its fuzz with the current
  millisecond and a fuzzed preview could never match the submitted result. With fuzz enabled on
  the preset, the real interval can therefore differ slightly from the preview.
- **Submission.** Submitting a review checks `expected_version`, returns `409` on mismatch, and
  writes the state update and the review row in one transaction.

## 7. Background work

`cmd/engram serve` starts these alongside the HTTP server and stops them on shutdown:

- the row retention worker and the media reclamation worker (`internal/retention`), always;
- the mail delivery worker (`internal/mail`) and the reminder and digest workers, when the mail
  outbox is wired; the mail outbox and the reminder, digest, and retention workers share
  `internal/worker`;
- the jobs runner (`internal/jobs`), which runs at most one optimisation job at a time and
  answers `409` when another job is already unfinished.

Each periodic worker has a task kind (`retention`, `media_gc`, `reminder`, `digest`,
`mail_delivery`) and is added to one `worker.Registry` before it starts; a worker that is not
started is not added. A round returns a summary of action counts (rows deleted, mails queued or
sent, never rows scanned). The registry keeps each worker's latest round in memory and records a
round in the `jobs` table, already finished, when it did work, failed, or was started by hand; a
round that did nothing writes no row, and a round cut short by shutdown is not recorded. The
`jobs.trigger` column tells the rows apart: `auto` (timer or wake-up), `manual` (an
administrator) and `user` (an optimisation request; a NULL trigger is an optimisation row
written before the column existed). Periodic rows are never queued or running, so the
optimiser's single-concurrency check and restart recovery never see them, and the row retention
worker deletes them 30 days after they finished. The admin jobs page reads the registry through
`GET /api/v1/admin/tasks`, starts a round with `POST /api/v1/admin/tasks/:kind/run` (the same
rules as a timer round), and lists the history with `GET /api/v1/admin/jobs`.

## 8. Frontend

- `frontend/src/lib/views/` holds one view per page, `frontend/src/lib/components/` the shared
  components, and `frontend/src/lib/api/` the typed client for the JSON endpoints.
- Vite has three entries: `frontend/index.html` (the SPA shell), `frontend/card-frame.html`
  (the card frame document) and `frontend/edit-frame.html` (the rich-text editing frame).
  `frontend/src/cardframe/` is the review frame runtime: it holds no Svelte component
  and reads no cookie; it writes the content sent by the parent page into `#qa`, re-executes the content
  scripts, typesets the face, attaches the shortcode controls to it, and posts height, keys, answers
  and links back to the parent. The frame typesets exactly the delimiters the reference Anki release
  typesets — inline `\(…\)` and display `\[…\]` — and nothing else. The Markdown dollar forms stay literal
  text on purpose: a dollar is also a price, a shell variable and a code character, and enabling the
  delimiter turns such text into a formula. `frontend/src/lib/mathjax/face-math.ts` is the gate both
  documents share, and the SPA typesetting configuration carries the same delimiter set, so one note
  renders one way in the page and in the frame. The MathJax script is requested only for a face that
  carries math, and the parent can ask for that load in advance with `prewarm`, so a reveal never waits
  for it. The labels of the controls the frame builds arrive in the
  `show` message rather than from a catalog: importing the catalog here would pull every locale file into
  the frame document.
  It also supplies the Anki reviewer environment a shared template expects: the body classes
  `card cardN` and `nightMode night_mode`, the browser and platform classes ported from Anki's
  `browser_selector.ts`, the `$`, `jQuery`, `getTypedAnswer`, `pycmd` and `bridgeCommand` globals, the
  answer controls' posted values, the image-occlusion surface `anki.imageOcclusion.setup()` (with
  the deprecated `anki.setupImageCloze` alias) that paints the server's occlusion shapes on a
  canvas over the picture, and engram's audio controls on every play marker. The frame
  turns each marker into the same audio, video or speech source the shortcodes produce, autoplays
  only the face's own tags when the deck allows it, and replays the face on `r` or `F5`.
- `frontend/src/editframe/` is the editing frame runtime. It parses the field HTML only inside the
  sandboxed document, applies the toolbar's range commands (`commands.ts`), handles paste and drop,
  switches between the rich surface, the plain-text textarea and the HTML source textarea, and posts
  `change`, `height` and upload requests back to the parent.
- `frontend/src/lib/components/CardFrame.svelte` is the only way a view embeds a card face: it owns
  the sandboxed iframe, sends `show` (with the card ordinal, side and media base) and `theme`, and
  forwards the frame's key presses and `answer {value}` messages to the view. The message contract
  between the two documents is:
  - parent to frame: `show {html, css, bodyClass, side, mediaBase, autoplay, holdAutoplay, avTags, labels, ordinal, seq, focus}`,
    `theme {dark}`, `prewarm`, `replay` and `autoplay {seq}`;
  - frame to parent: `ready`, `height {px}`, `key {key, code, ctrl, alt, shift, meta}`,
    `answer {value}`, `link {href}` and `autoplayed {seq}`.

  `labels` carries the catalog entries of the shortcode controls, `seq` is the number the frame echoes in
  its `shown` and `autoplayed` reports, and `focus` decides whether a question face takes the caret. A face sent
  with `holdAutoplay` renders at once but starts its tags only on an `autoplay` release carrying its `seq`; the
  frame reports `autoplayed` when the face's audio and speech have finished, when there is nothing to play, or
  at once when autoplay is off, and not when a click, a replay, or a new face cancelled them. The deck preview
  and the note editor's preview show both faces at the same time, and the review page mounts its answer face
  hidden and reveals it while the question face's audio may still be running. All three hold the second face's
  autoplay until the first face reports `autoplayed` for the face it now shows; a question shown as plain text
  without a frame leaves the answer face unheld. The frames are separate documents and would otherwise play over
  each other. A view that shows an answer later mounts the answer frame once the question face reports that it is
  on screen, and sends the face on reveal: the review page does this for both the self-rated and the machine-graded
  flow. The answer frame's
  document, its runtime and its MathJax therefore arrive while the learner reads the question, the first paint
  is not competing with them, and revealing and grading reuse one document instead of loading a second one.

  The frame sends no `key` for a key typed into an input, a textarea or a contenteditable element.
  Two exceptions forward Enter: Enter in the type-in input `#typeans` (after an `answer` carrying
  the typed text), and Enter in a single-line answer input. The parent accepts a message only when
  `event.source` is its own iframe's `contentWindow`, and validates every field before it acts. It
  opens a `link` target only when it is an `http` or `https` URL, in a new tab with `noopener`.
  `frontend/src/lib/components/RichTextField.svelte` is the way ordinary HTML note fields are edited: it owns
  the editing iframe and the toolbar, sends `load` and `command`, and writes the frame's `change`
  back into the form. Card-face and field HTML therefore never enter the parent DOM.
  The exact-name `engram_meta` field is instead owned by `ClozeAlternativesEditor.svelte`, which
  edits only its `cloze_accept` capability as JSON values and preserves unknown capabilities.
  `cloze-alternatives.ts` mirrors the existing cloze extraction semantics for number-and-text
  associations; the editor shows canonical text and occurrence context as text, not stored HTML.
  `frontend/src/lib/components/MailPreviewFrame.svelte` is the admin mail-template preview: it puts
  the complete server-rendered mail document into a sandboxed iframe with no script permission, so
  administrator-written HTML and CSS are only ever rendered inside a sandbox. The SPA's remaining
  HTML sinks are the per-item grading breakdown and the option labels `RadioGroup` renders, and
  `frontend/src/tests/html-sink-allowlist.test.ts` lists each of them with its reason.
- `frontend/src/lib/views/DeckPreviewView.svelte` is the deck content preview: one card at a time,
  front above back, with a cursor that steps card by card, a previous/next button pair, an editable
  card number, a note-step pair that skips the rest of the current note, and an order switch. In the
  note type order a second selector jumps to a note type's block; its options come from the response's
  `note_types` sections, whose first positions are that order's list positions. Its cards come from the
  session endpoint `GET /api/v1/decks/:id/preview/cards` (reader role, `LIMIT/OFFSET` pages), which
  renders both faces with the review renderer (`renderCard` and `faces` in `internal/web/review.go`),
  so the view shows the same answer controls, audio, TTS and image occlusion as review without a
  second renderer, and card HTML still reaches the page only through `CardFrame.svelte`. A note step
  asks the session endpoint `GET /api/v1/decks/:id/preview/note-step` where it lands, because a
  note's cards can cross a page and need not be adjacent in the list; the server resolves the
  neighbouring note in the same order the card list uses and returns the first card's position, or
  null when the deck has no other note in that direction.
- `frontend/src/lib/format.ts` is the only place numbers, percentages, byte counts, dates and raw field
  values become text; components pass the current locale. Dates and times are shown in the account's timezone, which
  the session payload carries and `timeZoneStore` (`frontend/src/lib/auth`) exposes, never in the browser's; an empty
  or unknown name reads as UTC, as in `internal/reviewday`. Admin pages whose times the server formats get them in the
  viewing admin's timezone, and a mail shows its times in the recipient's timezone followed by the zone name.
- UI text comes from `frontend/src/lib/i18n/locales/*.ts`, one file per shipped language
  (`zh-CN`, `zh-TW`, `en`, `ja`, `ko`, `es`, `fr`, `de`, `pt-BR`, `ru`). `frontend/src/lib/i18n/index.ts`
  loads exactly one of them, the reader's, with a dynamic import before the app mounts; a language switch
  loads the catalog it switches to before the store changes, so a reader never sees a key where a label
  belongs, and ten catalogs never ship in the entry chunk. Text produced by the
  server (emails, server-side messages) comes from `internal/i18n/locales/*.yaml` with the same
  language codes. Every catalog covers the same messages; a count-driven message may add the plural
  variants its own language selects (see `frontend/src/lib/i18n/plural.ts`).
- Tests run in two vitest suites: an SSR suite and a happy-dom suite for `*.client.ts` files.
  `svelte-check` type-checks the components.
