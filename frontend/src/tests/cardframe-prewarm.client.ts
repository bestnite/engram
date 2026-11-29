import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest';
import type { FrameRuntime } from '../cardframe/runtime';

/**
 * The frame's math warm-up and its delimiter set.
 *
 * A reveal that carries math used to load a 1.3 MB script inside the show that revealed the answer, so the answer waited for
 * it. The parent now asks for that load in advance with a `prewarm` message while the learner is still reading the question.
 * These cases assert the two halves of the contract: the warm-up loads the script without typesetting anything, and the script
 * is only requested for a face that carries a delimiter engram typesets.
 */

const MATHJAX_URL = '/static/v/test/js/mathjax/tex-chtml-full.js';

let parent: { postMessage: ReturnType<typeof vi.fn> };
let runtime: FrameRuntime | null = null;
let doc: Document;

/**
 * Builds a runtime against a fresh module graph. The MathJax loader caches its in-flight load per window, and the test window is
 * shared by every case in this file, so a case that expects "no script yet" needs a loader with no earlier load in it.
 */
async function createRuntime(doc: Document): Promise<FrameRuntime> {
  vi.resetModules();
  const module = await import('../cardframe/runtime');
  return module.createRuntime({ doc, parent: parent as unknown as Window });
}

function frameDocument(withMathJaxMeta = true): Document {
  const created = document.implementation.createHTMLDocument('card frame');
  if (withMathJaxMeta) {
    const meta = created.createElement('meta');
    meta.setAttribute('name', 'engram-mathjax');
    meta.setAttribute('content', MATHJAX_URL);
    created.head.appendChild(meta);
  }
  const body = created.createElement('body');
  const qa = created.createElement('div');
  qa.id = 'qa';
  body.appendChild(qa);
  created.documentElement.appendChild(body);
  return created;
}

function fromParent(data: unknown): MessageEvent {
  return new MessageEvent('message', { data, source: parent as unknown as MessageEventSource });
}

function show(html: string): MessageEvent {
  return fromParent({
    type: 'show',
    html,
    css: '',
    bodyClass: 'card',
    side: 'answer',
    mediaBase: '',
    autoplay: false,
    avTags: [],
    labels: {},
    ordinal: 0,
    seq: 1,
  });
}

function mathJaxScripts(): HTMLScriptElement[] {
  return Array.from(doc.head.querySelectorAll('script')).filter((script) => script.getAttribute('src') === MATHJAX_URL);
}

beforeEach(() => {
  parent = { postMessage: vi.fn() };
  doc = frameDocument();
  vi.stubGlobal(
    'MathJax',
    undefined,
  );
});

afterEach(() => {
  runtime?.destroy();
  runtime = null;
  delete (window as { MathJax?: unknown }).MathJax;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('card frame math warm-up', () => {
  it('loads the script on prewarm and typesets nothing', async () => {
    runtime = await createRuntime(doc);
    expect(mathJaxScripts()).toHaveLength(0);

    await runtime.handleMessage(fromParent({ type: 'prewarm' }));
    expect(mathJaxScripts()).toHaveLength(1);
    expect(doc.getElementById('qa')?.innerHTML).toBe('');
  });

  it('reuses the warmed instance instead of loading a second script', async () => {
    runtime = await createRuntime(doc);
    await runtime.handleMessage(fromParent({ type: 'prewarm' }));

    // The frame document never executes the script in this environment, so the API object stands in for what it installs.
    const typesetPromise = vi.fn().mockResolvedValue(undefined);
    (window as { MathJax?: unknown }).MathJax = { typesetPromise, typesetClear: vi.fn() };
    await runtime.handleMessage(show('<p>设 \\(x\\) 为未知数</p>'));

    expect(mathJaxScripts()).toHaveLength(1);
    expect(typesetPromise).toHaveBeenCalledTimes(1);
  });

  it('does not load MathJax for a face without math', async () => {
    runtime = await createRuntime(doc);
    await runtime.handleMessage(show('<p>没有公式的正文</p>'));

    expect(mathJaxScripts()).toHaveLength(0);
  });

  it('loads MathJax for an Anki delimiter and leaves the dollar forms as text', async () => {
    runtime = await createRuntime(doc);
    // A price and a Markdown formula are both text: engram typesets Anki's delimiters only, so neither requests the script.
    await runtime.handleMessage(show('<p>价格 $10，折扣后 $20。</p>'));
    await runtime.handleMessage(show('<p>块级 $$a+b$$</p>'));
    expect(mathJaxScripts()).toHaveLength(0);
    expect(doc.getElementById('qa')?.textContent).toBe('块级 $$a+b$$');

    // The load has no network in this environment, so the case reads the appended script before the show can finish and then
    // fails the load, which is the frame's own "a broken formula must not stop the card" path.
    const pending = runtime.handleMessage(show('<p>设 \\(x^{2}\\) 为未知数</p>'));
    await Promise.resolve();
    const scripts = mathJaxScripts();
    expect(scripts).toHaveLength(1);
    scripts[0]?.dispatchEvent(new Event('error'));
    await pending;
  });

  it('loads nothing when the frame entry carries no MathJax URL', async () => {
    doc = frameDocument(false);
    runtime = await createRuntime(doc);
    await runtime.handleMessage(fromParent({ type: 'prewarm' }));

    expect(doc.head.querySelectorAll('script')).toHaveLength(0);
  });
});
