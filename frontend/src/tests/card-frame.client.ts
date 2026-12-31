import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import CardFrame from '../lib/components/CardFrame.svelte';
import Harness from './card-frame-harness.svelte';
import HoldHarness from './card-frame-hold-harness.svelte';

/**
 * The parent side of the frame protocol.
 *
 * happy-dom gives a mounted iframe a `contentWindow`, so the tests can do exactly what a browser does: post a message into the
 * parent with that window as `source`, and spy on what the component sends back. The frame document itself never loads here.
 */

let instance: ReturnType<typeof mount> | null = null;

function frame(target: HTMLElement): HTMLIFrameElement {
  const element = target.querySelector<HTMLIFrameElement>('iframe[data-card-frame]');
  if (!element) throw new Error('no card frame rendered');
  return element;
}

/** Delivers one message to the parent page as if it came from `source`. */
function receive(source: MessageEventSource | null, data: unknown): void {
  window.dispatchEvent(new MessageEvent('message', { data, source }));
}

function posted(win: Window): Array<Record<string, unknown>> {
  return ((win.postMessage as unknown as { mock?: { calls: unknown[][] } }).mock?.calls ?? []).map(
    (call) => call[0] as Record<string, unknown>,
  );
}

/** Lets the effect that sends `show` run after the ready message. */
async function flush(): Promise<void> {
  for (let i = 0; i < 5; i += 1) await Promise.resolve();
  flushSync();
}

beforeEach(() => {
  document.documentElement.className = '';
});

afterEach(() => {
  if (instance) unmount(instance);
  instance = null;
  document.body.innerHTML = '';
  vi.restoreAllMocks();
});

function mountFrame(): HTMLElement {
  const target = document.createElement('div');
  document.body.appendChild(target);
  instance = mount(CardFrame, {
    target,
    props: { html: '<p>face</p>', css: '#qa{color:red}', bodyClass: 'card', side: 'question', mediaBase: '/fm/token/', title: 'Card face' },
  });
  flushSync();
  return target;
}

describe('CardFrame outbound messages', () => {
  it('sends the face only after ready, and sends it again when a prop changes', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(Harness, { target, props: { html: '<p>one</p>' } });
    flushSync();

    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    expect(posted(win)).toEqual([]);

    receive(win, { type: 'ready' });
    await flush();
    expect(posted(win)).toContainEqual({
      type: 'show',
      html: '<p>one</p>',
      css: '#qa{font-size:1rem}',
      bodyClass: 'card',
      side: 'question',
      mediaBase: '/fm/token/',
      autoplay: false,
      holdAutoplay: false,
      avTags: [],
      // The frame builds the shortcode controls, and it labels them from the catalog entries the parent sends: importing the
      // catalog there would pull every locale file into the frame document.
      labels: {
        'shortcode.audio.progress': expect.any(String),
        'shortcode.audio.progress.value': expect.any(String),
      },
      ordinal: 0,
      seq: 1,
      focus: true,
    });

    (target.querySelector('[data-testid="harness-next"]') as HTMLButtonElement).click();
    await flush();
    const shows = posted(win).filter((message) => message.type === 'show');
    expect(shows[shows.length - 1]?.html).toBe('<p>two</p>');
  });

  it('reports shown only for the latest show the frame finished', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(Harness, { target, props: { html: '<p>one</p>' } });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    const shownText = () => target.querySelector('[data-testid="harness-shown"]')?.textContent;

    receive(win, { type: 'ready' });
    await flush();
    expect(shownText()).toBe('false');
    receive(win, { type: 'shown', seq: 1 });
    await flush();
    expect(shownText()).toBe('true');

    // A new face resets the flag, and the late report of the previous show does not set it.
    (target.querySelector('[data-testid="harness-next"]') as HTMLButtonElement).click();
    await flush();
    expect(shownText()).toBe('false');
    receive(win, { type: 'shown', seq: 1 });
    await flush();
    expect(shownText()).toBe('false');
    receive(win, { type: 'shown', seq: 2 });
    await flush();
    expect(shownText()).toBe('true');
  });

  it('passes the answer position of the latest show to onshown, after the iframe takes the reported height', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    const reports: Array<{ height: string; answerTop: number | null }> = [];
    instance = mount(CardFrame, {
      target,
      props: {
        html: '<p>Q</p><hr id=answer><p>A</p>',
        css: '',
        bodyClass: 'card',
        side: 'answer',
        mediaBase: '/fm/token/',
        onshown: ({ frame: element, answerTop }: { frame: HTMLIFrameElement; answerTop: number | null }) =>
          reports.push({ height: element.style.height, answerTop }),
      },
    });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    receive(win, { type: 'ready' });
    await flush();

    // A report for an older show is not this face's.
    receive(win, { type: 'shown', seq: 0, answerTop: 10 });
    await flush();
    expect(reports).toEqual([]);

    receive(win, { type: 'height', px: 900 });
    receive(win, { type: 'shown', seq: 1, answerTop: 412 });
    await flush();
    expect(reports).toEqual([{ height: '900px', answerTop: 412 }]);
  });

  it('turns an invalid answer position into null', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    const tops: Array<number | null> = [];
    instance = mount(CardFrame, {
      target,
      props: {
        html: '<p>A</p>',
        css: '',
        bodyClass: 'card',
        side: 'answer',
        mediaBase: '/fm/token/',
        onshown: ({ answerTop }: { answerTop: number | null }) => tops.push(answerTop),
      },
    });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    receive(win, { type: 'ready' });
    await flush();
    for (const answerTop of ['412', -1, Number.NaN, 100001, undefined]) {
      receive(win, { type: 'shown', seq: 1, answerTop });
      await flush();
    }
    expect(tops).toEqual([null, null, null, null, null]);
  });

  it('tells the frame not to take the focus when the caller turns it off', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(CardFrame, {
      target,
      props: { html: '<p>Q</p>', css: '', bodyClass: 'card', side: 'question', mediaBase: '/fm/token/', focusAnswer: false },
    });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    receive(win, { type: 'ready' });
    await flush();
    expect(posted(win).find((message) => message.type === 'show')).toMatchObject({ focus: false });
  });

  it('ignores a shown report from another window', async () => {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(Harness, { target, props: { html: '<p>one</p>' } });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    receive(win, { type: 'ready' });
    await flush();
    receive(window, { type: 'shown', seq: 1 });
    await flush();
    expect(target.querySelector('[data-testid="harness-shown"]')?.textContent).toBe('false');
  });

  it('sends the current theme once after ready and again when the html class changes', async () => {
    const target = mountFrame();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    receive(win, { type: 'ready' });
    await flush();
    expect(posted(win)).toContainEqual({ type: 'theme', dark: false });

    document.documentElement.classList.add('dark');
    await flush();
    expect(posted(win)).toContainEqual({ type: 'theme', dark: true });
    expect(document.documentElement.classList.contains('dark')).toBe(true);
  });

  it('opens a reported link in a new tab with noopener, and refuses a non-http target', async () => {
    const target = mountFrame();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    const open = vi.spyOn(window, 'open').mockImplementation(() => null);

    receive(win, { type: 'link', href: 'https://example.com/page' });
    expect(open).toHaveBeenCalledWith('https://example.com/page', '_blank', 'noopener,noreferrer');

    open.mockClear();
    receive(win, { type: 'link', href: 'javascript:alert(1)' });
    expect(open).not.toHaveBeenCalled();
  });
});

describe('CardFrame inbound messages', () => {
  it('applies a height only from its own iframe', () => {
    const target = mountFrame();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    receive(window, { type: 'height', px: 250 });
    flushSync();
    expect(frame(target).style.height).not.toBe('250px');

    const other = document.createElement('iframe');
    document.body.appendChild(other);
    receive(other.contentWindow, { type: 'height', px: 251 });
    flushSync();
    expect(frame(target).style.height).not.toBe('251px');

    receive(win, { type: 'height', px: 250 });
    flushSync();
    expect(frame(target).style.height).toBe('250px');
  });

  it('ignores a malformed height and a malformed key, and forwards a valid key', () => {
    const target = mountFrame();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    receive(win, { type: 'height', px: 'tall' });
    receive(win, { type: 'height', px: -5 });
    receive(win, { type: 'key', key: 'a', code: 'KeyA', ctrl: 'yes' });
    flushSync();
    expect(frame(target).style.height).toBe('0px');
  });

  it('forwards a valid key to the caller', () => {
    const onkey = vi.fn();
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(CardFrame, {
      target,
      props: { html: '<p>face</p>', css: '', bodyClass: '', side: 'question', mediaBase: '', onkey, title: 'Card face' },
    });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    const message = { type: 'key', key: ' ', code: 'Space', ctrl: false, alt: false, shift: false, meta: false };
    receive(win, message);
    expect(onkey).toHaveBeenCalledWith({
      key: ' ',
      code: 'Space',
      ctrl: false,
      alt: false,
      shift: false,
      meta: false,
    });

    // The same message from another window is not this frame's key press.
    onkey.mockClear();
    receive(window, message);
    expect(onkey).not.toHaveBeenCalled();
  });

  it('renders the sandboxed iframe of the current build', () => {
    const target = mountFrame();
    const element = frame(target);
    expect(element.getAttribute('sandbox')).toBe('allow-scripts');
    expect(element.getAttribute('allow')).toBe('autoplay');
    expect(element.getAttribute('title')).toBe('Card face');
    expect(element.getAttribute('src')).toBe('/card-frame/dev');
  });
});

describe('CardFrame math warm-up', () => {
  function mountWithPrewarm(prewarm: boolean): HTMLElement {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(CardFrame, {
      target,
      props: {
        html: '',
        css: '',
        bodyClass: 'card',
        side: 'answer',
        mediaBase: '',
        prewarm,
        title: 'Answer face',
      },
    });
    flushSync();
    return target;
  }

  it('asks the frame to load MathJax once it is ready', async () => {
    const target = mountWithPrewarm(true);
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    receive(win, { type: 'ready' });
    await flush();

    expect(posted(win)).toContainEqual({ type: 'prewarm' });
  });

  it('sends no warm-up when the card has no math', async () => {
    const target = mountWithPrewarm(false);
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});

    receive(win, { type: 'ready' });
    await flush();

    expect(posted(win).filter((message) => message.type === 'prewarm')).toEqual([]);
  });
});

describe('CardFrame held autoplay', () => {
  async function mountHeld(onautoplayed?: () => void): Promise<{ target: HTMLElement; win: Window }> {
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(HoldHarness, { target, props: { onautoplayed } });
    flushSync();
    const win = frame(target).contentWindow!;
    vi.spyOn(win, 'postMessage').mockImplementation(() => {});
    receive(win, { type: 'ready' });
    await flush();
    return { target, win };
  }

  function click(target: HTMLElement, testId: string): void {
    (target.querySelector(`[data-testid="${testId}"]`) as HTMLButtonElement).click();
  }

  it('sends a held face with the hold set and releases it, without resending the face, when the hold turns off', async () => {
    const { target, win } = await mountHeld();
    const shows = () => posted(win).filter((message) => message.type === 'show');
    const releases = () => posted(win).filter((message) => message.type === 'autoplay');
    expect(shows()).toHaveLength(1);
    expect(shows()[0]).toMatchObject({ autoplay: true, holdAutoplay: true, seq: 1 });
    expect(releases()).toEqual([]);

    click(target, 'harness-release');
    await flush();
    expect(releases()).toEqual([{ type: 'autoplay', seq: 1 }]);
    expect(shows()).toHaveLength(1);

    // Holding again sends nothing: the face that was released keeps playing.
    click(target, 'harness-hold');
    await flush();
    expect(releases()).toHaveLength(1);
    expect(shows()).toHaveLength(1);
  });

  it('releases the latest show, not one the frame no longer shows', async () => {
    const { target, win } = await mountHeld();
    click(target, 'harness-next');
    await flush();
    click(target, 'harness-release');
    await flush();
    expect(posted(win).filter((message) => message.type === 'autoplay')).toEqual([{ type: 'autoplay', seq: 2 }]);
  });

  it('reports autoplayed only for the latest show of its own iframe', async () => {
    const onautoplayed = vi.fn();
    const { target, win } = await mountHeld(onautoplayed);

    // Another window, and a report without a number, are not this frame's face.
    receive(window, { type: 'autoplayed', seq: 1 });
    receive(win, { type: 'autoplayed' });
    await flush();
    expect(onautoplayed).not.toHaveBeenCalled();

    click(target, 'harness-next');
    await flush();
    receive(win, { type: 'autoplayed', seq: 1 });
    await flush();
    expect(onautoplayed).not.toHaveBeenCalled();

    receive(win, { type: 'autoplayed', seq: 2 });
    await flush();
    expect(onautoplayed).toHaveBeenCalledTimes(1);
  });
});
