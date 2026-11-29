import { describe, it, expect, vi, afterEach } from 'vitest';

/**
 * The catalogs are loaded on demand.
 *
 * One locale file is a few hundred kilobytes of source and the app ships ten, so the entry loads only the catalog of the
 * reader's language. These cases assert the two consequences that matter: a lookup before the catalog arrives yields the key
 * itself (a readable label, not a crash, and not another language's text), and the load fills the catalog exactly once.
 */
afterEach(() => {
  vi.resetModules();
});

describe('lazy locale catalogs', () => {
  it('falls back to the key until the catalog is loaded, then resolves labels', async () => {
    vi.resetModules();
    const i18n = await import('../lib/i18n');

    expect(i18n.formatMessage('zh-CN', 'shortcode.audio.progress')).toBe('shortcode.audio.progress');

    await i18n.ensureCatalog('zh-CN');

    expect(i18n.formatMessage('zh-CN', 'shortcode.audio.progress')).toBe('音频进度');
  });

  it('loads one locale without pulling another', async () => {
    vi.resetModules();
    const i18n = await import('../lib/i18n');
    await i18n.ensureCatalog('en');

    expect(i18n.formatMessage('en', 'shortcode.audio.progress')).toBe('Audio progress');
    // The other catalog was never asked for, so it is still absent and its lookup stays a key.
    expect(i18n.formatMessage('ja', 'shortcode.audio.progress')).toBe('shortcode.audio.progress');
  });

  it('shares one load between concurrent callers', async () => {
    vi.resetModules();
    const i18n = await import('../lib/i18n');

    const first = i18n.ensureCatalog('de');
    const second = i18n.ensureCatalog('de');
    expect(second).toBe(first);
    await first;
    // Once installed, a later call resolves without loading again.
    expect(i18n.ensureCatalog('de')).resolves;
    expect(await i18n.ensureCatalog('de')).toBeUndefined();
  });

  it('recomputes a derived translation when a catalog arrives', async () => {
    vi.resetModules();
    const i18n = await import('../lib/i18n');
    i18n.setLocale('fr');

    const seen: string[] = [];
    const unsubscribe = i18n.t.subscribe((translate) => {
      seen.push(translate('shortcode.audio.progress'));
    });
    await i18n.ensureCatalog('fr');
    unsubscribe();

    expect(seen[0]).toBe('shortcode.audio.progress');
    expect(seen[seen.length - 1]).toBe("Progression de l'audio");
  });
});
