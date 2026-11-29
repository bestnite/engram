import { registerCatalog } from '../lib/i18n';
import type { SupportedLocale } from '../lib/i18n/types';
import { zhCN } from '../lib/i18n/locales/zh-CN';
import { zhTW } from '../lib/i18n/locales/zh-TW';
import { en } from '../lib/i18n/locales/en';
import { ja } from '../lib/i18n/locales/ja';
import { ko } from '../lib/i18n/locales/ko';
import { es } from '../lib/i18n/locales/es';
import { fr } from '../lib/i18n/locales/fr';
import { de } from '../lib/i18n/locales/de';
import { ptBR } from '../lib/i18n/locales/pt-BR';
import { ru } from '../lib/i18n/locales/ru';

/**
 * Test setup: every locale is registered up front.
 *
 * The application loads only the catalog of the language the reader uses, and asserts that a missing catalog falls back to the
 * key. A test that renders a page asserts labels, so it needs the catalogs installed without waiting for a dynamic import;
 * registering them here keeps every case on the production code path except for the loading itself.
 */
const catalogs: Array<[SupportedLocale, Record<string, string>]> = [
  ['zh-CN', zhCN],
  ['zh-TW', zhTW],
  ['en', en],
  ['ja', ja],
  ['ko', ko],
  ['es', es],
  ['fr', fr],
  ['de', de],
  ['pt-BR', ptBR],
  ['ru', ru],
];

for (const [locale, catalog] of catalogs) registerCatalog(locale, catalog);
