import { writable, derived, get } from 'svelte/store';
import {
  type SupportedLocale,
  type LocaleCatalog,
  SUPPORTED_LOCALES,
  DEFAULT_LOCALE,
  FALLBACK_LOCALE,
} from './types';
/**
 * The loaded catalogs, by locale.
 *
 * One locale file is roughly 130 kB of source and the app ships ten catalogs, so importing them all up front put about
 * 312 kB of gzip into the SPA entry for every reader, who reads exactly one of them. The entry therefore loads the catalog
 * of the current locale before it mounts, and a language switch loads the catalog it switches to before the store changes,
 * so a reader never sees a key where a label belongs.
 */
const catalogs: Partial<Record<SupportedLocale, LocaleCatalog>> = {};

/**
 * The importer of each catalog. A dynamic import keeps every locale in its own chunk, and the list is written out one
 * locale per line because Vite resolves `import()` statically: a computed path would bundle nothing.
 */
const loaders: Record<SupportedLocale, () => Promise<LocaleCatalog>> = {
  'zh-CN': () => import('./locales/zh-CN').then((module) => module.zhCN),
  'zh-TW': () => import('./locales/zh-TW').then((module) => module.zhTW),
  en: () => import('./locales/en').then((module) => module.en),
  ja: () => import('./locales/ja').then((module) => module.ja),
  ko: () => import('./locales/ko').then((module) => module.ko),
  es: () => import('./locales/es').then((module) => module.es),
  fr: () => import('./locales/fr').then((module) => module.fr),
  de: () => import('./locales/de').then((module) => module.de),
  'pt-BR': () => import('./locales/pt-BR').then((module) => module.ptBR),
  ru: () => import('./locales/ru').then((module) => module.ru),
};

/** Bumped whenever a catalog arrives, so every derived translation function recomputes. */
const catalogRevision = writable(0);

const inFlight = new Map<SupportedLocale, Promise<void>>();

/**
 * registerCatalog installs one catalog without loading it. The test setup fills every locale this way, so a case can assert
 * labels without going through a dynamic import.
 */
export function registerCatalog(locale: SupportedLocale, catalog: LocaleCatalog): void {
  catalogs[locale] = catalog;
  catalogRevision.update((revision) => revision + 1);
}

/**
 * ensureCatalog loads the catalog of one locale and resolves once it is installed; repeated calls share one load. A failed
 * load leaves the locale unregistered, and every lookup then falls back to the key itself, which is a readable label rather
 * than a broken page.
 */
export function ensureCatalog(locale: SupportedLocale): Promise<void> {
  if (catalogs[locale]) return Promise.resolve();
  const running = inFlight.get(locale);
  if (running) return running;
  const load = loaders[locale]()
    .then((catalog) => {
      catalogs[locale] = catalog;
      catalogRevision.update((revision) => revision + 1);
    })
    .catch(() => {})
    .finally(() => inFlight.delete(locale));
  inFlight.set(locale, load);
  return load;
}

/**
 * Check whether a language code is supported
 */
export function isSupportedLocale(code: string | null | undefined): code is SupportedLocale {
  if (!code) return false;
  return SUPPORTED_LOCALES.includes(code as SupportedLocale);
}

/**
 * Match any language code to the nearest supported language.
 *
 * An exact code wins. Otherwise the base language decides, and Chinese — the one base with two
 * catalogs — is decided by script and region: Traditional script and the Taiwan, Hong Kong and
 * Macau regions select zh-TW, every other Chinese tag selects zh-CN. Portuguese always lands on
 * pt-BR, the only Portuguese catalog shipped.
 * e.g. 'zh-TW' and 'zh-Hant' -> zh-TW; 'zh', 'zh-CN', 'zh-SG' -> zh-CN; 'pt-PT' -> pt-BR;
 * 'en-US' -> en; 'fr-CA' -> fr.
 */
function matchSupportedLocale(lang: string | null | undefined): SupportedLocale | null {
  if (!lang) return null;
  const normalized = lang.trim().toLowerCase().replace(/_/g, '-');
  if (!normalized) return null;
  const exact = SUPPORTED_LOCALES.find((code) => code.toLowerCase() === normalized);
  if (exact) return exact;
  const [base, ...subtags] = normalized.split('-');
  if (base === 'zh') {
    const traditional =
      subtags.includes('hant') ||
      subtags.includes('tw') ||
      subtags.includes('hk') ||
      subtags.includes('mo');
    return traditional ? 'zh-TW' : 'zh-CN';
  }
  return SUPPORTED_LOCALES.find((code) => code.toLowerCase().split('-')[0] === base) ?? null;
}

export interface ResolveLocaleOptions {
  urlParam?: string | null;
  userSetting?: string | null;
  navigatorLang?: string | null;
  siteDefault?: SupportedLocale;
}

/**
 * Resolve language priority:
 * URL param ?lang=<code> > logged-in user's profile settings > navigator.language > site default language.
 * A browser language no catalog covers resolves to FALLBACK_LOCALE instead of the site default.
 */
export function resolveLocale(options: ResolveLocaleOptions = {}): SupportedLocale {
  const { urlParam, userSetting, navigatorLang, siteDefault = DEFAULT_LOCALE } = options;

  // 1. Explicit override via the URL parameter
  if (urlParam) {
    const matched = matchSupportedLocale(urlParam);
    if (matched) return matched;
  }

  // 2. User profile settings
  if (userSetting) {
    const matched = matchSupportedLocale(userSetting);
    if (matched) return matched;
  }

  // 3. Browser language preference: a stated preference no catalog covers is answered in the fallback
  // language, because the site default is reserved for visitors who state no preference at all.
  if (navigatorLang) {
    const matched = matchSupportedLocale(navigatorLang);
    if (matched) return matched;
    return FALLBACK_LOCALE;
  }

  // 4. Site default
  return siteDefault;
}

/**
 * Detect the initial language for the current environment
 */
function detectInitialLocale(): SupportedLocale {
  let urlParam: string | null = null;
  let navLang: string | null = null;

  if (typeof window !== 'undefined' && window.location) {
    const params = new URLSearchParams(window.location.search);
    urlParam = params.get('lang');
  }

  if (typeof navigator !== 'undefined') {
    navLang = navigator.language;
  }

  return resolveLocale({
    urlParam,
    navigatorLang: navLang,
  });
}

/**
 * Reactive store for the current language
 */
export const localeStore = writable<SupportedLocale>(detectInitialLocale());

/**
 * Switch language
 */
export function setLocale(locale: SupportedLocale): void {
  if (!isSupportedLocale(locale)) return;
  localeStore.set(locale);
  // A caller that can wait loads the catalog first with `ensureCatalog`, so the store changes with the labels already in
  // place; when it does not, the load starts here and the labels appear as soon as it lands.
  void ensureCatalog(locale);
}

/**
 * Current language code
 */
export function getLocale(): SupportedLocale {
  return get(localeStore);
}

/**
 * Translation text function
 */
export function formatMessage(
  locale: SupportedLocale,
  key: string,
  params?: Record<string, string | number>
): string {
  const catalog = catalogs[locale];
  let text = catalog?.[key] ?? catalogs[DEFAULT_LOCALE]?.[key] ?? key;

  if (params) {
    // A count-driven key carries one entry per plural category this language selects
    // (`.one`, `.few`, `.many`, ...; see PLURAL_BASE_KEYS). The category comes from the
    // locale's own plural rule, and a category without an entry falls back to the base
    // text, so a language that never selects it needs no variant.
    const count = pluralCount(params);
    if (count !== null) {
      const category = new Intl.PluralRules(locale).select(count);
      text = catalog?.[`${key}.${category}`] ?? text;
    }
    for (const [k, v] of Object.entries(params)) {
      // A function replacement keeps `$&`, `$'`, `` $` `` and `$$` in the value literal: a string
      // replacement would expand them as replacement patterns and corrupt the message.
      text = text.replace(new RegExp(`\\{${k}\\}`, 'g'), () => String(v));
    }
  }

  return text;
}

/**
 * Returns the value that selects a plural variant, or null when the message is
 * not count-driven. `count`, `total` and `days` are the parameter names the
 * catalogs use for a number that changes a noun.
 */
function pluralCount(params: Record<string, string | number>): number | null {
  for (const name of ['count', 'total', 'days']) {
    const value = params[name];
    if (typeof value === 'number' && Number.isFinite(value)) return value;
  }
  return null;
}

/**
 * Reactive translation store derived value
 */
export const t = derived([localeStore, catalogRevision], ([$locale]) => {
  return (key: string, params?: Record<string, string | number>): string => {
    return formatMessage($locale, key, params);
  };
});

export * from './types';
export * from './parity';
export * from './plural';
