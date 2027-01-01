import { describe, it, expect, vi, beforeEach } from 'vitest';
import {
  ApiClient,
  ApiClientError,
  getApiErrorMessageKey,
} from '../lib/api';
import type { DecksResponse, StatsSummary, StatsDetail, DueCardsResponse } from '../lib/api';
import { formatMessage } from '../lib/i18n';

describe('Centralized typed same-origin REST API client', () => {
  let mockFetch: ReturnType<typeof vi.fn>;
  let client: ApiClient;

  beforeEach(() => {
    mockFetch = vi.fn();
    client = new ApiClient({ fetch: mockFetch as unknown as typeof fetch });
  });

  describe('note preview faces', () => {
    it('loads session CSRF when absent and posts note_type plus fields to the deck preview route', async () => {
      const face = { html: '<p>safe</p>', css: '', body_class: 'card', side: 'front', media_base: '' };
      mockFetch
        .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true, user: null, csrf_token: 'preview-csrf' }), { status: 200 }))
        .mockResolvedValueOnce(new Response(JSON.stringify({ cards: [{ front: face, back: { ...face, html: '<p>answer</p>', side: 'back' } }] }), { status: 200 }));
      const fields = { front: '**question**', back: 'answer' };
      await expect(client.previewNote('deck /1', 'nt-basic', fields)).resolves.toEqual({
        cards: [{ front: face, back: { ...face, html: '<p>answer</p>', side: 'back' } }],
      });
      expect(mockFetch).toHaveBeenCalledTimes(2);
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/auth/session');
      const [url, init] = mockFetch.mock.calls[1]!;
      expect(url).toBe('/api/v1/decks/deck%20%2F1/notes/preview');
      expect(init?.method).toBe('POST');
      expect(init?.credentials).toBe('same-origin');
      expect(JSON.parse(String(init?.body))).toEqual({ note_type: 'nt-basic', fields });
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('preview-csrf');
    });
  });

  describe('deck package endpoints', () => {
    it('uses the existing SSR package download with filename and option switches', async () => {
      const bytes = new Blob(['package-bytes'], { type: 'application/zip' });
      mockFetch.mockResolvedValueOnce(new Response(bytes, { status: 200, headers: { 'Content-Disposition': 'attachment; filename="deck-8.apkg"' } }));
      const result = await client.downloadDeckPackage('8 /', { includeProgress: true, includeMedia: false, includeReviews: true, includeWeights: true });
      expect(result.filename).toBe('deck-8.apkg');
      expect(await result.blob.text()).toBe('package-bytes');
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/8%20%2F/package?format=apkg&include_progress=1&include_media=0&include_reviews=1&include_weights=1&include_engram_meta=1');
      expect(init?.credentials).toBe('same-origin');
      expect(new Headers(init?.headers).get('Accept')).toBe('application/octet-stream, application/zip');
    });

    it('sends the cloze metadata switch on by default and off when asked', async () => {
      mockFetch
        .mockResolvedValueOnce(new Response(new Blob(['on']), { status: 200 }))
        .mockResolvedValueOnce(new Response(new Blob(['off']), { status: 200 }));

      await client.downloadDeckPackage('5');
      await client.downloadDeckPackage('6', { includeEngramMeta: false });

      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/decks/5/package?format=apkg&include_media=1&include_engram_meta=1');
      expect(mockFetch.mock.calls[1]?.[0]).toBe('/api/v1/decks/6/package?format=apkg&include_media=1&include_engram_meta=0');
    });

    it('posts the cloze metadata switch in the batch export body', async () => {
      client.setCsrfToken('batch-csrf');
      mockFetch
        .mockResolvedValueOnce(new Response(new Blob(['zip']), { status: 200 }))
        .mockResolvedValueOnce(new Response(new Blob(['zip']), { status: 200 }));

      await client.exportDecksZip(['d1', 'd2']);
      await client.exportDecksZip(['d3'], {
        includeMedia: false,
        includeProgress: true,
        includeReviews: true,
        includeWeights: true,
        includeEngramMeta: false,
      });

      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/decks/export-zip');
      expect(JSON.parse(String(mockFetch.mock.calls[0]?.[1]?.body))).toEqual({
        deck_ids: ['d1', 'd2'],
        include_media: true,
        include_progress: false,
        include_reviews: false,
        include_weights: false,
        include_engram_meta: true,
      });
      expect(JSON.parse(String(mockFetch.mock.calls[1]?.[1]?.body))).toEqual({
        deck_ids: ['d3'],
        include_media: false,
        include_progress: true,
        include_reviews: true,
        include_weights: true,
        include_engram_meta: false,
      });
    });

    it('decodes a non-ASCII deck title from filename* (the exact header the server sends)', async () => {
      const bytes = new Blob(['package-bytes'], { type: 'application/zip' });
      mockFetch.mockResolvedValueOnce(new Response(bytes, {
        status: 200,
        headers: { 'Content-Disposition': "attachment; filename*=utf-8''%E6%97%A5%E8%AF%AD%20N2%20%E8%AF%8D%E6%B1%87.apkg" },
      }));
      const result = await client.downloadDeckPackage('8');
      expect(result.filename).toBe('日语 N2 词汇.apkg');
    });

    it('rejects review history without progress before making a request', async () => {
      await expect(client.downloadDeckPackage('3', { includeReviews: true })).rejects.toMatchObject({ code: 'invalid_request' });
      expect(mockFetch).not.toHaveBeenCalled();
    });

    it('posts multipart import options with session CSRF and leaves boundary generation to fetch', async () => {
      client.setCsrfToken('package-csrf');
      const report = { target: 'new_deck', dry_run: true, notes_created: 1, notes_updated: 0, notes_skipped: 0, cards_created: 1, media_new: 0, media_missing: 0, progress_applied: 0, progress_skipped: 0, progress_discarded: false, weights_applied: false, weights_discarded: false, errors: [] };
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify(report), { status: 200 }));
      const file = new File(['archive'], 'backup.apkg');
      await expect(client.importDeckPackage(file, { target: 'new_deck', dryRun: true, onConflict: 'skip', skipMissingMedia: true, applyWeights: true }))
        .resolves.toEqual(report);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/import');
      expect(init?.method).toBe('POST');
      expect(init?.credentials).toBe('same-origin');
      const headers = new Headers(init?.headers);
      expect(headers.get('X-CSRF-Token')).toBe('package-csrf');
      expect(headers.has('Content-Type')).toBe(false);
      const form = init?.body as FormData;
      expect(form.get('file')).toBeInstanceOf(File);
      expect((form.get('file') as File).name).toBe('backup.apkg');
      expect(Object.fromEntries(form.entries())).toMatchObject({ target: 'new_deck', dry_run: '1', on_conflict: 'skip', skip_missing_media: '1', apply_weights: '1' });
    });

    it('fetches a CSRF session token before multipart upload and keeps server errors', async () => {
      const sessionOnce = () => new Response(JSON.stringify({ authenticated: true, csrf_token: 'fresh-package-csrf' }), { status: 200 });
      const csrfRejected = () => new Response(JSON.stringify({ error: { code: 'csrf_failed', message: 'no' } }), { status: 403 });
      // Fetch the session before the first upload; after a rejection the client does "refetch the session + retry once verbatim",
      // so two rounds are prepared: when the retry fails the same way the error surfaces as usual instead of being swallowed by the self-healing logic (see session-recovery.test.ts).
      mockFetch.mockResolvedValueOnce(sessionOnce());
      mockFetch.mockResolvedValueOnce(csrfRejected());
      mockFetch.mockResolvedValueOnce(sessionOnce());
      mockFetch.mockResolvedValueOnce(csrfRejected());
      await expect(client.importDeckPackage(new File(['x'], 'a.apkg'), { target: 'new_deck' })).rejects.toMatchObject({ status: 403, code: 'csrf_failed' });
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/auth/session');
      expect(new Headers(mockFetch.mock.calls[1]?.[1]?.headers).get('X-CSRF-Token')).toBe('fresh-package-csrf');
    });
  });

  describe('deck content preview', () => {
    it('requests one rendered page with the frame header and the paging query', async () => {
      const page = {
        cards: [
          {
            card_id: 'c1',
            note_id: 'n1',
            note_type: 'Basic',
            template: 'Card 1',
            ordinal: 0,
            front: { html: '<p>front</p>', css: '.card{}', body_class: 'card', side: 'front', media_base: '/fm/t/' },
            back: { html: '<p>back</p>', css: '.card{}', body_class: 'card', side: 'back', media_base: '/fm/t/' },
            type_in: false,
            answer_includes_question: true,
            empty: false,
            edit_href: '/decks/d1/notes/n1',
          },
        ],
        total: 21,
        page: 2,
        per_page: 20,
        sort: 'note_type',
      };
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify(page), { status: 200 }));

      await expect(
        client.deckPreviewCards('deck /1', { page: 2, perPage: 20, sort: 'note_type' }, { frame: true }),
      ).resolves.toEqual(page);

      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/deck%20%2F1/preview/cards?page=2&per_page=20&sort=note_type');
      expect(init?.method ?? 'GET').toBe('GET');
      expect(init?.credentials).toBe('same-origin');
      expect(new Headers(init?.headers).get('X-Engram-Frame')).toBe('1');
    });

    it('omits the query and the frame header when nothing is asked', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ cards: [], total: 0, page: 1, per_page: 20, sort: 'created' }), { status: 200 }),
      );
      await client.deckPreviewCards('d1');
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/d1/preview/cards');
      expect(new Headers(init?.headers ?? {}).get('X-Engram-Frame')).toBeNull();
    });

    it('resolves a note step with the cursor, direction and order', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ position: 7 }), { status: 200 }));
      await expect(
        client.deckPreviewNoteStep('deck /1', { from: 3, direction: 'next', sort: 'note_type' }),
      ).resolves.toEqual({ position: 7 });

      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/deck%20%2F1/preview/note-step?from=3&dir=next&sort=note_type');
      expect(init?.method ?? 'GET').toBe('GET');
      expect(init?.credentials).toBe('same-origin');
      expect(new Headers(init?.headers ?? {}).get('X-Engram-Frame')).toBeNull();
    });
  });

  describe('SPA media library list', () => {
    it('loads the readable media library over same-origin JSON and keeps no bearer token', async () => {
      const sha = 'a'.repeat(64);
      const item = { sha256: sha, mime: 'image/png', bytes: 12, url: `/media/${sha}`, created_at: '2026-10-07T00:00:00Z' };
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ items: [item], next_cursor: 'next-token' }), { status: 200 }));
      await expect(client.listMedia()).resolves.toEqual({ items: [item], next_cursor: 'next-token' });
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/media');
      expect(init?.credentials).toBe('same-origin');
      expect(new Headers(init?.headers).get('Accept')).toBe('application/json');
      expect(new Headers(init?.headers).has('Authorization')).toBe(false);
    });

    it('passes the cursor as a query parameter when paginating', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ items: [], next_cursor: '' }), { status: 200 }));
      await expect(client.listMedia({ cursor: 'cursor tok/1' })).resolves.toEqual({ items: [], next_cursor: '' });
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/media?cursor=cursor+tok%2F1');
    });

    it('preserves the stable server error code on failure', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }), { status: 401 }));
      await expect(client.listMedia()).rejects.toMatchObject({ status: 401, code: 'unauthorized' });
    });
  });

  describe('SPA editor media upload', () => {
    it('posts multipart to the deck upload route with session CSRF and no JSON content type', async () => {
      client.setCsrfToken('upload-csrf');
      const sha = 'b'.repeat(64);
      const result = { sha256: sha, mime: 'image/png', bytes: 12, url: `/media/${sha}`, name: `${sha}.png` };
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify(result), { status: 201 }));
      const file = new File(['png-bytes'], 'pic.png', { type: 'image/png' });
      await expect(client.uploadDeckMedia('deck /1', file)).resolves.toEqual(result);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/decks/deck%20%2F1/media');
      expect(init?.method).toBe('POST');
      expect(init?.credentials).toBe('same-origin');
      const headers = new Headers(init?.headers);
      expect(headers.get('X-CSRF-Token')).toBe('upload-csrf');
      // The multipart boundary is generated by the browser: the body must not be treated as a string and forced to application/json.
      expect(headers.has('Content-Type')).toBe(false);
      const form = init?.body as FormData;
      expect(form.get('file')).toBeInstanceOf(File);
      expect((form.get('file') as File).name).toBe('pic.png');
    });

    it('fetches a CSRF session token before upload and keeps stable server error codes', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true, csrf_token: 'fresh-upload-csrf' }), { status: 200 }));
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: 'media_magic_mismatch', message: 'no' } }), { status: 422 }));
      await expect(client.uploadDeckMedia('3', new File(['x'], 'a.txt'))).rejects.toMatchObject({ status: 422, code: 'media_magic_mismatch' });
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/auth/session');
      expect(new Headers(mockFetch.mock.calls[1]?.[1]?.headers).get('X-CSRF-Token')).toBe('fresh-upload-csrf');
    });

    it('rejects a response that breaks the /media/<sha256> contract', async () => {
      client.setCsrfToken('upload-csrf');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ sha256: 'not-a-hash', mime: 'image/png', bytes: 1, url: 'javascript:alert(1)' }), { status: 201 }));
      await expect(client.uploadDeckMedia('3', new File(['x'], 'a.png'))).rejects.toMatchObject({ code: 'invalid_response' });
    });

    it.each([
      ['a missing name', undefined],
      ['the name of other bytes', `${'c'.repeat(64)}.png`],
      ['a path instead of a name', `../${'b'.repeat(64)}.png`],
      ['a name without an extension', 'b'.repeat(64)],
      ['a markup-breaking extension', `${'b'.repeat(64)}.png" onerror="x`],
    ])('rejects an upload response with %s', async (_label, name) => {
      client.setCsrfToken('upload-csrf');
      const sha = 'b'.repeat(64);
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ sha256: sha, mime: 'image/png', bytes: 1, url: `/media/${sha}`, name }), { status: 201 }),
      );
      await expect(client.uploadDeckMedia('3', new File(['x'], 'a.png'))).rejects.toMatchObject({ code: 'invalid_response' });
    });
  });

  describe('frame media base', () => {
    it('reads the deck media base for the editor', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ media_base: '/fm/token/' }), { status: 200 }));
      await expect(client.frameMediaBase('deck /1')).resolves.toBe('/fm/token/');
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/decks/deck%20%2F1/frame-media-base');
    });

    it('keeps the stable error of a refused request', async () => {
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: 'forbidden', message: 'no' } }), { status: 403 }));
      await expect(client.frameMediaBase('3')).rejects.toMatchObject({ status: 403, code: 'forbidden' });
    });
  });

  describe('basic note batch creation', () => {
    it('loads a session CSRF token and posts a typed basic note batch', async () => {
      mockFetch
        .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true, user: null, csrf_token: 'new-csrf' }), { status: 200 }))
        .mockResolvedValueOnce(new Response(JSON.stringify({ created: 1, updated: 0, skipped: 0, errors: [], dry_run: false }), { status: 200 }));

      const payload = { notes: [{ note_type: 'nt-basic', fields: { front: 'Q', back: 'A' }, tags: ['topic'] }] };
      await expect(client.createNotes('deck /1', payload)).resolves.toMatchObject({ created: 1 });
      expect(mockFetch).toHaveBeenCalledTimes(2);
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/auth/session');
      const [url, init] = mockFetch.mock.calls[1]!;
      expect(url).toBe('/api/v1/decks/deck%20%2F1/notes');
      expect(init?.method).toBe('POST');
      expect(init?.credentials).toBe('same-origin');
      expect(JSON.parse(init?.body as string)).toEqual(payload);
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('new-csrf');
      expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
    });

    it('preserves server validation errors', async () => {
      client.setCsrfToken('csrf');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: 'invalid_request', message: 'Invalid note.' } }), { status: 400 }));
      await expect(client.createNotes('8', { notes: [{ note_type: 'nt-basic', fields: { front: '', back: 'A' }, tags: [] }] }))
        .rejects.toSatisfy((err: unknown) => err instanceof ApiClientError && err.code === 'invalid_request');
    });
  });

  describe('API key management requests', () => {
    it('uses CSRF for create/revoke and keeps keys scope payload explicit', async () => {
      client.setCsrfToken('csrf-test');
      mockFetch
        .mockResolvedValueOnce(new Response(JSON.stringify({ key: { id: 1, name: 'cli', prefix: 'fcard_ab', scopes: 'read', created_at: '' }, plaintext: 'secret-once' }), { status: 201 }))
        .mockResolvedValueOnce(new Response(JSON.stringify({ revoked: true, id: 1 }), { status: 200 }));
      const created = await client.createAPIKey({ name: 'cli', scopes: ['read'] });
      expect(created.plaintext).toBe('secret-once');
      const createCall = mockFetch.mock.calls[0]!;
      const createInit = createCall[1] as RequestInit;
      expect(new Headers(createInit.headers).get('X-CSRF-Token')).toBe('csrf-test');
      expect(JSON.parse(createInit.body as string)).toEqual({ name: 'cli', scopes: ['read'] });
      await client.deleteAPIKey('1');
      const deleteCall = mockFetch.mock.calls[1]!;
      expect(deleteCall[0]).toBe('/api/v1/keys/1');
      expect(new Headers((deleteCall[1] as RequestInit).headers).get('X-CSRF-Token')).toBe('csrf-test');
    });

    it('passes an expiry timestamp through to the create request', async () => {
      client.setCsrfToken('csrf-test');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ key: { id: 2, name: 'cli', prefix: 'fcard_ab', scopes: 'read', created_at: '' }, plaintext: 'secret-once' }), { status: 201 }));
      const expiresAt = '2030-01-01T00:00:00.000Z';
      await client.createAPIKey({ name: 'cli', scopes: ['read'], expires_at: expiresAt });
      const createCall = mockFetch.mock.calls[0]!;
      expect(JSON.parse((createCall[1] as RequestInit).body as string)).toEqual({ name: 'cli', scopes: ['read'], expires_at: expiresAt });
    });
  });

  it('loads the explicit per-visible-deck queue count contract', async () => {
    const response = { decks: [{ deck_id: '7', new_count: 2, review_count: 4 }] };
    mockFetch.mockResolvedValueOnce(new Response(JSON.stringify(response), { status: 200 }));
    await expect(client.getDeckQueueCounts()).resolves.toEqual(response);
    expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/decks/queue-counts');
    expect(mockFetch.mock.calls[0]?.[1]).toMatchObject({ credentials: 'same-origin' });
  });

  describe('Request boundary and same-origin credentials', () => {
    it('always sends credentials: same-origin and Accept: application/json', async () => {
      const mockResponse: DecksResponse = {
        decks: [
          {
            id: '1',
            name: '默认卡组',
            description: '系统默认卡组',
            new_per_day: 20,
            reviews_per_day: 100,
            preset_id: '1',
            created_at: '2026-10-06T00:00:00Z',
            role: 'owner',
          },
        ],
      };

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(mockResponse), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getDecks();

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const call = mockFetch.mock.calls[0];
      expect(call).toBeDefined();
      const [url, init] = call!;
      expect(url).toBe('/api/v1/decks');

      // Verify the same-origin HttpOnly credential policy (never an API key, always the same-origin cookie)
      expect(init?.credentials).toBe('same-origin');

      // Verify the request headers include Accept: application/json and carry no Authorization header
      const headers = new Headers(init?.headers);
      expect(headers.get('Accept')).toBe('application/json');
      expect(headers.has('Authorization')).toBe(false);

      // Verify the returned data structure matches its types
      expect(result.decks).toHaveLength(1);
      expect(result.decks[0]?.id).toBe('1');
      expect(result.decks[0]?.name).toBe('默认卡组');
    });

    it('respects optional baseUrl if configured', async () => {
      const customClient = new ApiClient({
        baseUrl: 'https://example.com',
        fetch: mockFetch as unknown as typeof fetch,
      });

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ decks: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await customClient.getDecks();
      expect(mockFetch).toHaveBeenCalledWith(
        'https://example.com/api/v1/decks',
        expect.objectContaining({ credentials: 'same-origin' })
      );
    });

    it('parses empty deck list correctly', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ decks: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getDecks();
      expect(result.decks).toEqual([]);
    });

    it('handles 204 No Content gracefully', async () => {
      mockFetch.mockResolvedValueOnce(new Response(null, { status: 204 }));
      const result = await client.request<void>('/api/v1/dummy');
      expect(result).toBeUndefined();
    });
  });

  describe('Note updates', () => {
    it('sends a typed PATCH payload with the session CSRF token and maps the response', async () => {
      client.setCsrfToken('session-csrf');
      const updated = { id: '7', deck_id: '3', note_type: 'nt-basic', fields: { front: '<' + 'img onerror=alert(1)>' }, tags: ['safe'], created_at: '', updated_at: '', external_ref: '' };
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify(updated), { status: 200 }));
      const result = await client.updateNote('7', { note_type: 'nt-basic', fields: updated.fields, tags: ['safe'] });
      expect(result).toEqual(updated);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/notes/7');
      expect(init?.method).toBe('PATCH');
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('session-csrf');
      expect(JSON.parse(String(init?.body))).toEqual({ note_type: 'nt-basic', fields: updated.fields, tags: ['safe'] });
    });

    it('surfaces server validation and permission errors', async () => {
      for (const [status, code] of [[400, 'invalid_request'], [403, 'insufficient_role']] as const) {
        mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code, message: 'no' } }), { status }));
        await expect(client.updateNote('1', { note_type: 'nt-basic', fields: {} })).rejects.toMatchObject({ status, code });
      }
    });

    it('uses DELETE with session CSRF and preserves REST permission errors', async () => {
      client.setCsrfToken('delete-csrf');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ deleted: true, id: '7' }), { status: 200 }));
      await expect(client.deleteNote('7')).resolves.toEqual({ deleted: true, id: '7' });
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/notes/7');
      expect(init?.method).toBe('DELETE');
      expect(init?.credentials).toBe('same-origin');
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('delete-csrf');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({ error: { code: 'insufficient_role', message: 'denied' } }), { status: 403 }));
      await expect(client.deleteNote('7')).rejects.toMatchObject({ status: 403, code: 'insufficient_role' });
    });
  });

  describe('HTTP error code handling with Go error envelope', () => {
    it('handles 401 Unauthorized safely and parses error code', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'unauthorized',
              message: 'Authentication is required.',
            },
          }),
          {
            status: 401,
            headers: { 'Content-Type': 'application/json' },
          }
        )
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(401);
        expect(apiErr.code).toBe('unauthorized');
        expect(apiErr.isUnauthorized).toBe(true);
        expect(apiErr.isForbidden).toBe(false);
        return true;
      });
    });

    it('handles 403 Forbidden and insufficient_role errors', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'insufficient_role',
              message: 'Your role on this deck is not sufficient for this action.',
            },
          }),
          {
            status: 403,
            headers: { 'Content-Type': 'application/json' },
          }
        )
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(403);
        expect(apiErr.code).toBe('insufficient_role');
        expect(apiErr.isForbidden).toBe(true);
        return true;
      });
    });

    it('handles 409 Conflict and version_conflict errors', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'version_conflict',
              message: 'The resource was changed by someone else. Reload and try again.',
            },
          }),
          {
            status: 409,
            headers: { 'Content-Type': 'application/json' },
          }
        )
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(409);
        expect(apiErr.code).toBe('version_conflict');
        expect(apiErr.isConflict).toBe(true);
        return true;
      });
    });

    it('handles 404 Not Found error', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'not_found',
              message: 'The requested resource was not found.',
            },
          }),
          {
            status: 404,
            headers: { 'Content-Type': 'application/json' },
          }
        )
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(404);
        expect(apiErr.code).toBe('not_found');
        expect(apiErr.isNotFound).toBe(true);
        return true;
      });
    });

    it('handles 429 Rate Limited error', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'rate_limited',
              message: 'Rate limit exceeded.',
            },
          }),
          {
            status: 429,
            headers: { 'Content-Type': 'application/json' },
          }
        )
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(429);
        expect(apiErr.code).toBe('rate_limited');
        expect(apiErr.isRateLimited).toBe(true);
        return true;
      });
    });
  });

  describe('Malformed JSON and network failures fallback', () => {
    it('handles malformed JSON on 200 OK without crashing', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response('{"decks": [invalid json', {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(200);
        expect(apiErr.code).toBe('invalid_response');
        return true;
      });
    });

    it('handles non-JSON error response (e.g. HTML 502/500 gateway error) with status fallback', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response('<html><body>502 Bad Gateway</body></html>', {
          status: 502,
          headers: { 'Content-Type': 'text/html' },
        })
      );

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(502);
        expect(apiErr.code).toBe('internal_error');
        return true;
      });
    });

    it('handles network failure (fetch throws) as network_error', async () => {
      mockFetch.mockRejectedValueOnce(new TypeError('Failed to fetch'));

      await expect(client.getDecks()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(0);
        expect(apiErr.code).toBe('network_error');
        expect(apiErr.isNetworkError).toBe(true);
        return true;
      });
    });
  });

  describe('Local error message-code mapping and i18n isolation', () => {
    it('maps error codes to frontend catalog keys without exposing backend English detail', () => {
      const errUnauthorized = new ApiClientError('HTTP 401', {
        status: 401,
        code: 'unauthorized',
      });
      const keyUnauthorized = getApiErrorMessageKey(errUnauthorized);
      expect(keyUnauthorized).toBe('error.unauthorized');
      expect(formatMessage('zh-CN', keyUnauthorized)).toBe('未登录或会话已过期');
      expect(formatMessage('en', keyUnauthorized)).toBe('Authentication required');

      const errForbidden = new ApiClientError('HTTP 403', {
        status: 403,
        code: 'forbidden',
      });
      const keyForbidden = getApiErrorMessageKey(errForbidden);
      expect(keyForbidden).toBe('error.forbidden');
      expect(formatMessage('zh-CN', keyForbidden)).toBe('没有访问权限');
      expect(formatMessage('en', keyForbidden)).toBe('Access denied');

      const errConflict = new ApiClientError('HTTP 409', {
        status: 409,
        code: 'version_conflict',
      });
      const keyConflict = getApiErrorMessageKey(errConflict);
      expect(keyConflict).toBe('error.conflict');
      expect(formatMessage('zh-CN', keyConflict)).toBe('内容已在别处更新，请刷新后重试');
      expect(formatMessage('en', keyConflict)).toBe('This was changed elsewhere. Refresh and try again.');

      const errRateLimited = new ApiClientError('HTTP 429', {
        status: 429,
        code: 'rate_limited',
      });
      const keyRateLimited = getApiErrorMessageKey(errRateLimited);
      expect(keyRateLimited).toBe('error.rate_limited');
      expect(formatMessage('zh-CN', keyRateLimited)).toBe('请求过于频繁，请稍后重试');
      expect(formatMessage('en', keyRateLimited)).toBe('Too many requests, please try again later');

      const errNotFound = new ApiClientError('HTTP 404', {
        status: 404,
        code: 'not_found',
      });
      const keyNotFound = getApiErrorMessageKey(errNotFound);
      expect(keyNotFound).toBe('error.not_found');
      expect(formatMessage('zh-CN', keyNotFound)).toBe('请求的资源不存在');
      expect(formatMessage('en', keyNotFound)).toBe('Resource not found');

      const errNetwork = new ApiClientError('Network failed', {
        status: 0,
        code: 'network_error',
      });
      const keyNetwork = getApiErrorMessageKey(errNetwork);
      expect(keyNetwork).toBe('error.network');
      expect(formatMessage('zh-CN', keyNetwork)).toBe('网络连接失败，请检查网络设置');
      expect(formatMessage('en', keyNetwork)).toBe('Network error, please check connection');

      const errInvalidResponse = new ApiClientError('Invalid JSON', {
        status: 200,
        code: 'invalid_response',
      });
      const keyInvalidResponse = getApiErrorMessageKey(errInvalidResponse);
      expect(keyInvalidResponse).toBe('error.invalid_response');
      expect(formatMessage('zh-CN', keyInvalidResponse)).toBe('服务器响应格式异常');
      expect(formatMessage('en', keyInvalidResponse)).toBe('Invalid server response');

      const errUnknown = new Error('Random JS error');
      const keyUnknown = getApiErrorMessageKey(errUnknown);
      expect(keyUnknown).toBe('error.unknown');
      expect(formatMessage('zh-CN', keyUnknown)).toBe('操作失败，请稍后重试');
      expect(formatMessage('en', keyUnknown)).toBe('Operation failed, please try again');

      const errCsrfFailed = new ApiClientError('HTTP 403', {
        status: 403,
        code: 'csrf_failed',
      });
      const keyCsrfFailed = getApiErrorMessageKey(errCsrfFailed);
      expect(keyCsrfFailed).toBe('error.csrf_failed');
      expect(formatMessage('zh-CN', keyCsrfFailed)).toBe('页面已过期，请刷新后重试');
      expect(formatMessage('en', keyCsrfFailed)).toBe('This page has expired. Refresh and try again.');
    });
  });

  describe('CSRF token awareness on mutating requests', () => {
    it('fetches a session token before creating a deck and posts the typed payload', async () => {
      const deck = {
        id: '12',
        name: 'Biology',
        description: 'Cells',
        new_per_day: 20,
        reviews_per_day: 200,
        preset_id: '4',
        created_at: '2026-10-06T00:00:00Z',
      };
      mockFetch
        .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true, user: null, csrf_token: 'fresh-token' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }))
        .mockResolvedValueOnce(new Response(JSON.stringify(deck), {
          status: 201,
          headers: { 'Content-Type': 'application/json' },
        }));

      const input = { name: 'Biology', description: 'Cells', preset_id: '' };
      await expect(client.createDeck(input)).resolves.toEqual(deck);
      expect(mockFetch).toHaveBeenCalledTimes(2);
      expect(mockFetch.mock.calls[0]?.[0]).toBe('/api/v1/auth/session');
      const [url, init] = mockFetch.mock.calls[1]!;
      expect(url).toBe('/api/v1/decks');
      expect(init?.method).toBe('POST');
      expect(init?.credentials).toBe('same-origin');
      expect(JSON.parse(init?.body as string)).toEqual(input);
      expect(new Headers(init?.headers).get('X-CSRF-Token')).toBe('fresh-token');
    });

    it('preserves stable server validation codes when deck creation fails', async () => {
      client.setCsrfToken('csrf');
      mockFetch.mockResolvedValueOnce(new Response(JSON.stringify({
        error: { code: 'deck_name_invalid', message: 'Invalid deck name.' },
      }), { status: 400, headers: { 'Content-Type': 'application/json' } }));

      await expect(client.createDeck({
        name: '', description: '', preset_id: '',
      })).rejects.toSatisfy((err: unknown) => err instanceof ApiClientError && err.code === 'deck_name_invalid');
    });

    it('manages CSRF token state', () => {
      expect(client.getCsrfToken()).toBeNull();
      client.setCsrfToken('test-csrf-token-123');
      expect(client.getCsrfToken()).toBe('test-csrf-token-123');
      client.setCsrfToken(null);
      expect(client.getCsrfToken()).toBeNull();
    });

    it('attaches X-CSRF-Token header to mutating requests (PATCH, POST) when token is configured', async () => {
      client.setCsrfToken('csrf-token-xyz');
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            profile: {
              display_name: 'Updated Name',
              locale: 'en',
              timezone: 'UTC',
              day_cutoff_hour: 4,
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await client.updateProfile({
        display_name: 'Updated Name',
        locale: 'en',
        timezone: 'UTC',
        day_cutoff_hour: 4,
      });

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/profile');
      expect(init?.method).toBe('PATCH');
      expect(init?.credentials).toBe('same-origin');

      const headers = new Headers(init?.headers);
      expect(headers.get('X-CSRF-Token')).toBe('csrf-token-xyz');
      expect(headers.get('Content-Type')).toBe('application/json');
      expect(headers.get('Accept')).toBe('application/json');
    });

    it('does not attach X-CSRF-Token on GET requests even if token is configured', async () => {
      client.setCsrfToken('csrf-token-xyz');
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ decks: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await client.getDecks();
      const [, init] = mockFetch.mock.calls[0]!;
      const headers = new Headers(init?.headers);
      expect(headers.has('X-CSRF-Token')).toBe(false);
    });

    it('allows overriding the CSRF token via options on updateProfile', async () => {
      client.setCsrfToken('global-token');
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            profile: {
              id: 1,
              username: 'alice',
              email: 'alice@example.com',
              display_name: 'Alice',
              locale: 'zh-CN',
              timezone: 'UTC',
              day_cutoff_hour: 4,
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await client.updateProfile(
        { display_name: 'Alice', locale: 'zh-CN', timezone: 'UTC', day_cutoff_hour: 4 },
        { csrfToken: 'explicit-token' }
      );
      const [, init] = mockFetch.mock.calls[0]!;
      const headers = new Headers(init?.headers);
      expect(headers.get('X-CSRF-Token')).toBe('explicit-token');
    });
  });

  describe('User profile and locale API methods', () => {
    it('updateLocale issues a PATCH with the locale payload', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ locale: 'en' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const res = await client.updateLocale('en');
      expect(res.locale).toBe('en');

      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/settings/locale');
      expect(init?.method).toBe('PATCH');
      expect(JSON.parse(init?.body as string)).toEqual({ locale: 'en' });
    });

    it('getProfile fetches and unwraps user profile payload', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            profile: {
              id: 1,
              username: 'alice',
              display_name: 'Alice',
              locale: 'zh-CN',
              timezone: 'Asia/Shanghai',
              day_cutoff_hour: 4,
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        )
      );

      const profile = await client.getProfile();
      expect(profile.display_name).toBe('Alice');
      expect(profile.locale).toBe('zh-CN');
      expect(profile.timezone).toBe('Asia/Shanghai');
      expect(profile.day_cutoff_hour).toBe(4);
    });

    it('getProfile raises ApiClientError with not_found on 404 (detects API gap)', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: {
              code: 'not_found',
              message: 'Route not found',
            },
          }),
          { status: 404, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getProfile()).rejects.toSatisfy((err: unknown) => {
        return err instanceof ApiClientError && err.isNotFound && err.status === 404;
      });
    });

    it('updateProfile throws ApiClientError on invalid response format', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response('<html>502 Bad Gateway</html>', {
          status: 502,
          headers: { 'Content-Type': 'text/html' },
        })
      );

      await expect(
        client.updateProfile({
          display_name: 'Bob',
          locale: 'en',
          timezone: 'UTC',
        })
      ).rejects.toSatisfy((err: unknown) => {
        return err instanceof ApiClientError && err.status === 502 && err.code === 'internal_error';
      });
    });
  });

  describe('GET /api/v1/stats/summary data wiring and contract fixtures', () => {
    it('requests GET /api/v1/stats/summary with same-origin credentials and parses Go fixture', async () => {
      // Captured from the real response shape of the Go test visible_scope_test.go:TestStatsVisibleContentButFullReviewHistory
      const goFixture: StatsSummary = {
        decks: 1,
        notes: 1,
        cards: 1,
        due: 1,
        new_today: 1,
        new_total: 1,
        new_available: 3,
        reviews_today: 2,
        reviews_total: 2,
        retention: 0.5,
        retention_total: 2,
        retention_passed: 1,
      };

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(goFixture), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getStatsSummary();

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/stats/summary');
      expect(init?.credentials).toBe('same-origin');
      const headers = new Headers(init?.headers);
      expect(headers.get('Accept')).toBe('application/json');
      expect(headers.has('Authorization')).toBe(false);

      expect(result).toEqual(goFixture);
      expect(result.decks).toBe(1);
      expect(result.due).toBe(1);
      expect(result.new_today).toBe(1);
      expect(result.new_total).toBe(1);
      expect(result.new_available).toBe(3);
      expect(result.reviews_today).toBe(2);
      expect(result.reviews_total).toBe(2);
      expect(result.retention).toBe(0.5);
    });

    it('correctly handles empty/revoked stats fixture without fabricating values', async () => {
      const revokedFixture: StatsSummary = {
        decks: 0,
        notes: 0,
        cards: 0,
        due: 0,
        new_today: 0,
        new_total: 0,
        new_available: 0,
        reviews_today: 0,
        reviews_total: 0,
        retention: 0,
        retention_total: 0,
        retention_passed: 0,
      };

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(revokedFixture), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getStatsSummary();
      expect(result).toEqual(revokedFixture);
      expect(result.decks).toBe(0);
      expect(result.due).toBe(0);
      expect(result.retention).toBe(0);
    });

    it('handles 401 Unauthorized for stats/summary', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: 'unauthorized', message: 'Authentication required' },
          }),
          { status: 401, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getStatsSummary()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(401);
        expect(apiErr.code).toBe('unauthorized');
        expect(apiErr.isUnauthorized).toBe(true);
        return true;
      });
    });

    it('handles 403 Forbidden / insufficient scope for stats/summary', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: 'insufficient_role', message: 'Scope required' },
          }),
          { status: 403, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getStatsSummary()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(403);
        expect(apiErr.isForbidden).toBe(true);
        return true;
      });
    });
  });

  describe('GET /api/v1/stats/detail data wiring and contract fixtures', () => {
    it('requests GET /api/v1/stats/detail with same-origin credentials and parses the raw measures', async () => {
      // Same source as the Go test internal/web/stats_api_test.go:TestStatsDetailMatchesStoreMeasures.
      const goFixture: StatsDetail = {
        generated_at: '2026-10-06T12:00:00Z',
        empty: false,
        volume: { today: 2, last_7_days: 3, last_30_days: 3 },
        due: { today: 1, tomorrow: 0, within_7_days: 0, within_30_days: 0, later: 0, new: 0 },
        retention: {
          total: 2,
          passed: 2,
          rate: 1,
          buckets: [{ label: '1-7d', total: 2, passed: 2, rate: 1 }],
        },
        time_spent: { total_ms: 3000, count: 2, avg_ms: 1500, median_ms: 1500 },
        streak: { current: 2, longest: 2 },
        curve: [{ day: '2026-10-06', new: 0, review: 2 }],
        curve_from: '2026-09-07',
        curve_to: '2026-10-06',
        decks: [
          { deck_id: '1', name: 'Stats deck', review: 1, new: 0, reviews: 3, retention: 1, retention_total: 2, elapsed_ms: 3000 },
        ],
        tags: [{ tag: 'algebra', reviews: 3, retention: 1, retention_total: 2 }],
        grades: [
          { source: 'self', count: 2 },
          { source: 'typed', count: 1 },
        ],
      };

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(goFixture), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getStatsDetail();

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/stats/detail');
      expect(init?.credentials).toBe('same-origin');
      const headers = new Headers(init?.headers);
      expect(headers.get('Accept')).toBe('application/json');
      expect(headers.has('Authorization')).toBe(false);

      expect(result).toEqual(goFixture);
      expect(result.volume.today).toBe(2);
      expect(result.due.today).toBe(1);
      expect(result.decks[0]?.name).toBe('Stats deck');
    });

    it('handles 401 Unauthorized for stats/detail', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: 'unauthorized', message: 'Authentication required' },
          }),
          { status: 401, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getStatsDetail()).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(401);
        expect(apiErr.isUnauthorized).toBe(true);
        return true;
      });
    });
  });

  describe('GET /api/v1/review/due query semantics and contract fixtures', () => {
    it('requests GET /api/v1/review/due with no query params when query is omitted', async () => {
      const fixture: DueCardsResponse = { cards: [] };
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(fixture), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getDueCards();

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/review/due');
      expect(init?.credentials).toBe('same-origin');
      expect(result.cards).toEqual([]);
    });

    it('opens a review session with the same query semantics as the due read', async () => {
      const fixture = { cards: [], queue_size: 0, new_remaining: 0, remaining: 0 };
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(fixture), { status: 200, headers: { 'Content-Type': 'application/json' } })
      );

      const result = await client.startReview({ deck: ['1', '2'], tag: ['文化传承'], limit: 500 });

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/review/start?deck=1&deck=2&tag=%E6%96%87%E5%8C%96%E4%BC%A0%E6%89%BF&limit=500');
      // The inline first-card render enters the card frame, so its request must ask for frame-ready HTML.
      expect(new Headers(init?.headers).get('X-Engram-Frame')).toBe('1');
      expect(result.queue_size).toBe(0);
    });

    it('requests /api/v1/review/start with no query params when the scope is empty', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ cards: [], queue_size: 0, new_remaining: 0, remaining: 0 }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await client.startReview();

      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/review/start');
      expect(new Headers(init?.headers).get('X-Engram-Frame')).toBe('1');
    });

    it('appends repeated deck query params matching Go Gin c.QueryArray("deck") semantics', async () => {
      // Corresponds to the Go test review_scope_test.go:TestDueCardsAcceptsRepeatedDeckParams
      const goFixture: DueCardsResponse = {
        cards: [
          {
            card_id: '101',
            note_id: '201',
            deck_id: '1',
            state: 'review',
            due_at: '2026-10-06T00:00:00Z',
            retrievability: 0.88,
            fields: { front: 'question 1', back: 'answer 1' },
            tags: ['biology'],
            template: 'forward',
            version: 0,
            answer_control: null,
            machine_graded: false,
            field_order: ['front', 'back'],
          },
          {
            card_id: '102',
            note_id: '202',
            deck_id: '2',
            state: 'new',
            due_at: '2026-10-06T00:00:00Z',
            retrievability: 0,
            fields: { front: 'question 2', back: 'answer 2' },
            tags: ['chemistry'],
            version: 0,
            answer_control: null,
            machine_graded: false,
            field_order: ['front', 'back'],
          },
        ],
      };

      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify(goFixture), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getDueCards({ deck: ['1', '2'], limit: 50 });

      expect(mockFetch).toHaveBeenCalledTimes(1);
      const [url, init] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/review/due?deck=1&deck=2&limit=50');
      expect(init?.credentials).toBe('same-origin');
      expect(result.cards).toHaveLength(2);
      expect(result.cards[0]?.card_id).toBe('101');
      expect(result.cards[0]?.deck_id).toBe('1');
      expect(result.cards[0]?.fields).toEqual({ front: 'question 1', back: 'answer 1' });
      expect(result.cards[1]?.card_id).toBe('102');
      expect(result.cards[1]?.deck_id).toBe('2');
    });

    it('handles single deck param correctly', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ cards: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await client.getDueCards({ deck: '42' });

      const [url] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/review/due?deck=42');
    });

    it('appends repeated tag params after the deck (Go c.QueryArray("tag"))', async () => {
      // Corresponds to the Go test review_tags_test.go:TestDueCardsFiltersByTagREST
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ cards: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      await client.getDueCards({ deck: 'd1', tag: ['文化传承', 'a,b'], limit: 500 });

      const [url] = mockFetch.mock.calls[0]!;
      const params = new URL(String(url), 'http://localhost').searchParams;
      expect(params.getAll('deck')).toEqual(['d1']);
      // Tags are passed one by one verbatim, not split on commas.
      expect(params.getAll('tag')).toEqual(['文化传承', 'a,b']);
      expect(params.get('limit')).toBe('500');
    });

    it('lists a deck\'s tags from GET /api/v1/decks/:id/tags', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(JSON.stringify({ tags: [{ tag: '创新', notes: 2 }] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      );

      const result = await client.getDeckTags('d 1');

      const [url] = mockFetch.mock.calls[0]!;
      expect(url).toBe('/api/v1/decks/d%201/tags');
      expect(result.tags).toEqual([{ tag: '创新', notes: 2 }]);
    });

    it('handles 400 Bad Request when deck param is invalid (reproducing TestDueCardsRejectsBadDeckParam)', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: 'invalid_request', message: 'Invalid deck ID' },
          }),
          { status: 400, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getDueCards({ deck: 'not-a-public-id' })).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(400);
        expect(apiErr.code).toBe('invalid_request');
        return true;
      });
    });

    it('handles 403 Forbidden when deck is unreadable (reproducing TestDueCardsFailsWholeRequestForUnreadableDeck)', async () => {
      mockFetch.mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            error: { code: 'forbidden', message: 'You do not have access to this deck' },
          }),
          { status: 403, headers: { 'Content-Type': 'application/json' } }
        )
      );

      await expect(client.getDueCards({ deck: '999' })).rejects.toSatisfy((err: unknown) => {
        expect(err).toBeInstanceOf(ApiClientError);
        const apiErr = err as ApiClientError;
        expect(apiErr.status).toBe(403);
        expect(apiErr.code).toBe('forbidden');
        expect(apiErr.isForbidden).toBe(true);
        return true;
      });
    });
  });
});
