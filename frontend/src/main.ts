import './app.css';
import { mount } from 'svelte';
import App from './App.svelte';
import { formatMessage, getLocale } from './lib/i18n';
import { setShortcodeTranslator } from './lib/shortcodes';

// The shortcode controls label themselves through an installed translator rather than importing the catalog, so that the
// card frame can build the same controls from the labels its parent sends without pulling every locale file into its
// document. This entry installs the catalog-backed one for every SPA page.
setShortcodeTranslator((key, params) => formatMessage(getLocale(), key, params));

const target = document.getElementById('app');
if (!target) {
  throw new Error('Root element #app was not found');
}

const app = mount(App, {
  target,
});

export default app;
