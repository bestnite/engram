import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest';
import { createRuntime, type FrameRuntime } from '../cardframe/runtime';

/**
 * The labels of the frame's audio and speech controls come from the parent, not from the frame's own document.
 *
 * The frame is a sandboxed document with an opaque origin, and reading the labels from the application catalog there would
 * pull every locale file into it: the catalog is the bulk of the shared bundle. The parent already holds the catalog, so it
 * sends the entries the controls need with the face, and the frame installs them as its translator. `<html lang>` therefore
 * no longer decides the labels; it stays for the document's own rendering rules.
 */

let parent: { postMessage: ReturnType<typeof vi.fn> };
let runtime: FrameRuntime | null = null;

const LABELS = {
  'shortcode.audio.progress': 'Audio progress',
  'shortcode.audio.progress.value': '{position} of {total} seconds',
  'shortcode.audio.play': 'Play audio',
};

function fromParent(data: unknown): MessageEvent {
  return new MessageEvent('message', { data, source: parent as unknown as MessageEventSource });
}

function showAudio(labels: Record<string, string> = LABELS): MessageEvent {
  return fromParent({
    type: 'show',
    html: '<p><span class="engram-audio" data-audio-src="/fm/token/clip.mp3">clip.mp3</span></p>',
    css: '',
    bodyClass: '',
    side: 'question',
    mediaBase: '/fm/token/',
    autoplay: false,
    avTags: [],
    labels,
    ordinal: 0,
  });
}

beforeEach(() => {
  parent = { postMessage: vi.fn() };
  document.documentElement.lang = '';
  document.head.innerHTML = '';
  document.body.innerHTML = '<div id="qa"></div>';
});

afterEach(() => {
  runtime?.destroy();
  runtime = null;
  document.documentElement.lang = '';
  vi.restoreAllMocks();
});

describe('card frame labels', () => {
  it('labels the controls from the entries the parent sent', async () => {
    runtime = createRuntime({ parent: parent as unknown as Window });
    await runtime.handleMessage(showAudio());

    const track = document.querySelector('#qa input[data-shortcode-progress]');
    expect(track).not.toBeNull();
    expect(track?.getAttribute('aria-label')).toBe('Audio progress');
  });

  it('ignores <html lang> now that the parent supplies the labels', async () => {
    document.documentElement.lang = 'zh-CN';
    runtime = createRuntime({ parent: parent as unknown as Window });
    await runtime.handleMessage(showAudio());

    const track = document.querySelector('#qa input[data-shortcode-progress]');
    expect(track?.getAttribute('aria-label')).toBe('Audio progress');
  });

  it('falls back to the catalog key when the parent sent no entry', async () => {
    runtime = createRuntime({ parent: parent as unknown as Window });
    await runtime.handleMessage(showAudio({}));

    const track = document.querySelector('#qa input[data-shortcode-progress]');
    expect(track?.getAttribute('aria-label')).toBe('shortcode.audio.progress');
  });
});
