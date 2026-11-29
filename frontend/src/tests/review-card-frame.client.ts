import { describe, it, expect, afterEach, vi } from 'vitest';
import { mount, unmount, flushSync } from 'svelte';
import ReviewView from '../lib/views/ReviewView.svelte';
import type { ApiClient, DueCard } from '../lib/api';
import { setLocale } from '../lib/i18n';
import { face, faces } from './card-face-fixture';
import { frames, shownFaces, postAnswerFromFrame, frameDocument, reportShown } from './card-frame-fixture';
import { REVIEW_BACK_CSS, REVIEW_FRONT_CSS } from '../lib/card-frame';

/**
 * The review page's card faces leave the parent DOM: every face — the question, the revealed answer and a graded result's
 * answer — is handed to the sandboxed frame, and the parent markup keeps only the controls and the plain-text fallback.
 * These cases assert the content that reaches the frame, so moving the sink does not weaken "the stored HTML, never the raw
 * field text".
 */
describe('ReviewView card faces in the frame', () => {
  let instance: ReturnType<typeof mount> | null = null;

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  async function flush(): Promise<void> {
    for (let i = 0; i < 20; i++) await Promise.resolve();
    flushSync();
  }

  async function mountView(card: DueCard, client: Partial<ApiClient>): Promise<HTMLElement> {
    setLocale('zh-CN');
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(ReviewView, {
      target,
      props: { client: { getDueCards: vi.fn().mockResolvedValue({ cards: [card] }), ...client } as unknown as ApiClient },
    });
    await flush();
    return target;
  }

  it('hands the front and the revealed back to one frame each, with the response media base', async () => {
    const card: DueCard = {
      card_id: 'b1',
      note_id: 'n1',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { front: 'RAW-FRONT-TEXT', back: 'RAW-BACK-TEXT' },
      tags: [],
      template: 'forward',
      version: 0,
      answer_control: null,
      machine_graded: false,
      field_order: ['front', 'back'],
    };
    const renderReviewCard = vi.fn().mockResolvedValue({
      card_id: 'b1',
      ...faces('<p><strong>Stored</strong> front</p>', '<p><em>Stored</em> back</p>', '/fm/token/'),
      edit_href: '/decks/d1/notes/n1',
    });
    const target = await mountView(card, { renderReviewCard });

    // The request asks for frame-ready HTML: relative media names plus the base they resolve against.
    expect(renderReviewCard).toHaveBeenCalledWith({ card_id: 'b1', deck: undefined, tags: undefined }, { frame: true });
    const question = await shownFaces(target);
    // The answer frame is already mounted, hidden, so the reveal needs no frame load; until then it holds no face.
    expect(question.map((face) => face.side)).toEqual(['question', 'answer']);
    expect(question[0]).toMatchObject({ html: '<p><strong>Stored</strong> front</p>', side: 'question', mediaBase: '/fm/token/' });
    expect(question[1]).toMatchObject({ html: '', avTags: [] });
    expect(target.querySelector('[data-testid="review-answer"]')).toBeNull();
    // The raw field text stays out of the parent page entirely.
    expect(target.textContent).not.toContain('RAW-FRONT-TEXT');

    (target.querySelector('[data-testid="review-reveal"]') as HTMLElement).click();
    await flush();

    const shown = await shownFaces(target);
    expect(shown.map((face) => face.side)).toEqual(['question', 'answer']);
    expect(shown[1]).toMatchObject({ html: '<p><em>Stored</em> back</p>', mediaBase: '/fm/token/' });
    expect(target.textContent).not.toContain('RAW-BACK-TEXT');
  });

  it('hides the question on reveal when the response says the answer already shows it', async () => {
    const card: DueCard = {
      card_id: 'a1',
      note_id: 'n1',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { Front: 'Q', Back: 'A' },
      tags: [],
      template: 't0',
      version: 0,
      answer_control: null,
      machine_graded: false,
      field_order: ['Front', 'Back'],
    };
    const renderReviewCard = vi.fn().mockResolvedValue({
      card_id: 'a1',
      ...faces('<p>Q</p>', '<p>Q</p><hr id=answer><p>A</p>', '/fm/token/'),
      answer_includes_question: true,
      edit_href: '/decks/d1/notes/n1',
    });
    const target = await mountView(card, { renderReviewCard });
    const front = () => target.querySelector('[data-testid="review-front"]') as HTMLElement;
    expect(front().classList.contains('hidden')).toBe(false);

    (target.querySelector('[data-testid="review-reveal"]') as HTMLElement).click();
    await flush();

    // The question frame is hidden, not removed, and the answer face is shown on its own.
    expect(front().classList.contains('hidden')).toBe(true);
    expect(front().querySelector('iframe[data-card-frame]')).not.toBeNull();
    const shown = await shownFaces(target);
    expect(shown[1]).toMatchObject({ html: '<p>Q</p><hr id=answer><p>A</p>', side: 'answer' });
    expect(target.querySelector('[data-testid="review-answer"]')?.classList.contains('border-t')).toBe(false);
  });

  it('hands a graded result answer to the frame and keeps the parent free of the answer HTML', async () => {
    const card: DueCard = {
      card_id: 'g1',
      note_id: 'n2',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { prompt: 'Capital of France?', answer: 'Paris' },
      tags: [],
      template: 'forward',
      version: 0,
      answer_control: 'text',
      machine_graded: true,
      field_order: ['prompt', 'answer'],
    };
    const submitGradedReview = vi.fn().mockResolvedValue({
      card_id: 'g1',
      state: 'learning',
      version: 1,
      remaining: 0,
      queue_size: 0,
      new_remaining: 0,
      cards: [],
      feedback: {
        verdict: 'correct',
        score: 1,
        rating: 3,
        answer_html: '<strong>Paris</strong>',
        back: face('<strong>Paris</strong>', { side: 'back', media_base: '/fm/graded/' }),
        given: 'paris',
      },
    });
    const target = await mountView(card, {
      renderReviewCard: vi.fn().mockResolvedValue({
        card_id: 'g1',
        ...faces('<p>Capital of France?</p>', '<strong>Paris</strong>', '/fm/token/'),
        edit_href: '/decks/d1/notes/n2',
      }),
      submitGradedReview,
    });

    // The answer control lives in the frame and posts its value; the parent submits what arrived.
    await postAnswerFromFrame(target, 'question', 'Paris');
    (target.querySelector('[data-testid="review-graded-submit"]') as HTMLElement).click();
    await flush();

    expect(submitGradedReview).toHaveBeenCalledTimes(1);
    expect(submitGradedReview.mock.calls[0]![1]).toEqual({ frame: true });
    const shown = await shownFaces(target);
    // The answer frame is mounted with the card and carries the feedback's own media base once the grading result arrives.
    const answer = shown.find((face) => face.side === 'answer');
    expect(answer).toMatchObject({ html: '<strong>Paris</strong>', mediaBase: '/fm/graded/' });
    expect(target.querySelector('[data-testid="review-graded-result"]')?.textContent).not.toContain('Paris');
  });

  it('mounts the graded answer frame with the card, warms its math, and keeps it through the reveal', async () => {
    const card: DueCard = {
      card_id: 'g2',
      note_id: 'n3',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { prompt: 'Solve', answer: 'x = 2' },
      tags: [],
      template: 'forward',
      version: 0,
      answer_control: 'text',
      machine_graded: true,
      field_order: ['prompt', 'answer'],
    };
    const target = await mountView(card, {
      renderReviewCard: vi.fn().mockResolvedValue({
        card_id: 'g2',
        ...faces('<p>Solve \\(x^{2}=4\\)</p>', '<p>\\(x=2\\)</p>', '/fm/token/'),
        edit_href: '/decks/d1/notes/n3',
      }),
      revealGradedAnswer: vi.fn().mockResolvedValue({
        card_id: 'g2',
        revealed: true,
        answer_html: '<p>\\(x=2\\)</p>',
        back: face('<p>\\(x=2\\)</p>', { side: 'back', media_base: '/fm/reveal/' }),
      }),
    });

    const answerFrame = () => frames(target).find((candidate) => candidate.getAttribute('data-side') === 'answer');
    await shownFaces(target);
    const before = answerFrame();
    expect(before).toBeTruthy();
    // The card carries math on both faces, so the answer frame loads MathJax while the learner reads the question instead of
    // while the answer is being revealed.
    const sent = ((before!.contentWindow!.postMessage as unknown as { mock?: { calls: unknown[][] } }).mock?.calls ?? []).map(
      (call) => call[0] as Record<string, unknown>,
    );
    expect(sent).toContainEqual({ type: 'prewarm' });

    (target.querySelector('[data-testid="review-graded-reveal"]') as HTMLElement).click();
    await flush();

    // The reveal feeds the same document instead of mounting a second one.
    expect(answerFrame()).toBe(before);
    expect(frames(target)).toHaveLength(2);
    expect((await shownFaces(target)).find((shown) => shown.side === 'answer')).toMatchObject({
      html: '<p>\\(x=2\\)</p>',
      mediaBase: '/fm/reveal/',
    });
  });

  it('keeps the graded answer frame through the grading result', async () => {
    const card: DueCard = {
      card_id: 'g3',
      note_id: 'n4',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { prompt: 'Solve', answer: 'x = 2' },
      tags: [],
      template: 'forward',
      version: 0,
      answer_control: 'text',
      machine_graded: true,
      field_order: ['prompt', 'answer'],
    };
    const target = await mountView(card, {
      renderReviewCard: vi.fn().mockResolvedValue({
        card_id: 'g3',
        ...faces('<p>Solve \\(x^{2}=4\\)</p>', '<p>\\(x=2\\)</p>', '/fm/token/'),
        edit_href: '/decks/d1/notes/n4',
      }),
      submitGradedReview: vi.fn().mockResolvedValue({
        card_id: 'g3',
        state: 'learning',
        version: 1,
        remaining: 0,
        queue_size: 0,
        new_remaining: 0,
        cards: [],
        feedback: {
          verdict: 'correct',
          score: 1,
          rating: 3,
          answer_html: '<p>\\(x=2\\)</p>',
          back: face('<p>\\(x=2\\)</p>', { side: 'back', media_base: '/fm/graded/' }),
          given: '2',
        },
      }),
    });

    const answerFrame = () => frames(target).find((candidate) => candidate.getAttribute('data-side') === 'answer');
    await shownFaces(target);
    const before = answerFrame();
    expect(before).toBeTruthy();

    await postAnswerFromFrame(target, 'question', '2');
    (target.querySelector('[data-testid="review-graded-submit"]') as HTMLElement).click();
    await flush();

    expect(answerFrame()).toBe(before);
    expect(frames(target)).toHaveLength(2);
    expect((await shownFaces(target)).find((shown) => shown.side === 'answer')).toMatchObject({
      html: '<p>\\(x=2\\)</p>',
      mediaBase: '/fm/graded/',
    });
  });

  it('writes the note type CSS and the server body class into the frame document', async () => {
    const card: DueCard = {
      card_id: 'n1',
      note_id: 'n1',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { front: 'Question', back: 'Answer' },
      tags: [],
      template: 'forward',
      version: 0,
      answer_control: null,
      machine_graded: false,
      field_order: ['front', 'back'],
    };
    // A note type that styles the card body itself: the front and the back carry different rules and class lists, so the
    // case proves each frame takes its own side's object instead of sharing one.
    const frontCSS = '.card { color: rgb(1, 2, 3); }';
    const backCSS = '.card { color: rgb(9, 8, 7); }';
    const target = await mountView(card, {
      renderReviewCard: vi.fn().mockResolvedValue({
        card_id: 'n1',
        front: { html: '<p>Question</p>', css: frontCSS, body_class: 'card type-front', side: 'front', media_base: '/fm/token/' },
        back: { html: '<p>Answer</p>', css: backCSS, body_class: 'card type-back', side: 'back', media_base: '/fm/token/' },
        edit_href: '',
      }),
    });

    (target.querySelector('[data-testid="review-reveal"]') as HTMLElement).click();
    await flush();

    const shown = await shownFaces(target);
    expect(shown.map((face) => face.side)).toEqual(['question', 'answer']);

    // The question frame: the engram typography first, then the note type rule, so the note type's colour wins.
    const front = await frameDocument(shown[0]!);
    const frontStyle = front.head.querySelector('style[data-card-css]');
    expect(frontStyle?.textContent).toBe(`${REVIEW_FRONT_CSS}\n${frontCSS}`);
    expect(front.body.className).toBe('card type-front card1');

    // The answer frame takes the back object: its own CSS and its own class list.
    const back = await frameDocument(shown[1]!);
    const backStyle = back.head.querySelector('style[data-card-css]');
    expect(backStyle?.textContent).toBe(`${REVIEW_BACK_CSS}\n${backCSS}`);
    expect(back.body.className).toBe('card type-back card1');
  });

  it('retries the render request from the failure notice and clears it on success', async () => {
    const card: DueCard = {
      card_id: 'r1',
      note_id: 'n1',
      deck_id: 'd1',
      state: 'new',
      due_at: '',
      retrievability: 0,
      fields: { text: '<p><ruby>你好<rt>nǐ hǎo</rt></ruby></p>' },
      tags: [],
      template: 'cloze',
      version: 0,
      answer_control: null,
      machine_graded: false,
      field_order: ['text'],
    };
    const renderReviewCard = vi
      .fn()
      .mockRejectedValueOnce(new Error('render failed'))
      .mockResolvedValueOnce({
        card_id: 'r1',
        ...faces('<p>你好</p>', '<p>nǐ hǎo</p>', '/fm/token/'),
        edit_href: '/decks/d1/notes/n1',
      });
    const target = await mountView(card, { renderReviewCard });

    // The failed request shows the notice above a plain-text fallback, whose markup was reduced to text.
    expect(target.querySelector('[data-testid="review-render-notice"]')).not.toBeNull();
    expect(target.textContent).toContain('卡片内容暂时没有加载出来');
    expect(target.textContent).toContain('你好');
    expect(target.textContent).not.toContain('<p>');

    const retry = target.querySelector('[data-testid="review-render-retry"]') as HTMLElement;
    expect(retry).not.toBeNull();
    retry.click();
    await flush();

    // The retry asks the same card again and the successful response clears the notice.
    expect(renderReviewCard).toHaveBeenCalledTimes(2);
    expect(renderReviewCard.mock.calls[1]![0]).toMatchObject({ card_id: 'r1' });
    expect(target.querySelector('[data-testid="review-render-notice"]')).toBeNull();
    expect((await shownFaces(target))[0]).toMatchObject({ html: '<p>你好</p>', side: 'question' });
  });
});

describe('ReviewView question placeholder', () => {
  let instance: ReturnType<typeof mount> | null = null;

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    document.body.innerHTML = '';
    vi.restoreAllMocks();
  });

  async function flush(): Promise<void> {
    for (let i = 0; i < 20; i++) await Promise.resolve();
    flushSync();
  }

  const card: DueCard = {
    card_id: 'p1',
    note_id: 'n1',
    deck_id: 'd1',
    state: 'new',
    due_at: '',
    retrievability: 0,
    fields: { front: 'RAW-FRONT', back: 'RAW-BACK' },
    tags: [],
    template: 'forward',
    version: 0,
    answer_control: null,
    machine_graded: false,
    field_order: ['front', 'back'],
  };

  async function mountView(renderReviewCard: ReturnType<typeof vi.fn>): Promise<HTMLElement> {
    setLocale('zh-CN');
    const target = document.createElement('div');
    document.body.appendChild(target);
    instance = mount(ReviewView, {
      target,
      props: {
        client: {
          getDueCards: vi.fn().mockResolvedValue({ cards: [card] }),
          renderReviewCard,
        } as unknown as ApiClient,
      },
    });
    await flush();
    return target;
  }

  function placeholder(target: HTMLElement): Element | null {
    return target.querySelector('[data-testid="review-face-loading"]');
  }

  function questionFrameWrapper(target: HTMLElement): HTMLElement {
    const frame = target.querySelector('[data-testid="review-front"] iframe[data-card-frame]');
    if (!frame?.parentElement) throw new Error('no question frame');
    return frame.parentElement;
  }

  it('covers the question until the faces arrive', async () => {
    const renderReviewCard = vi.fn().mockReturnValue(new Promise(() => {}));
    const target = await mountView(renderReviewCard);
    expect(placeholder(target)).not.toBeNull();
    expect(questionFrameWrapper(target).className).toContain('opacity-0');
  });

  it('keeps the placeholder while the frame renders and drops it once the frame reports shown', async () => {
    const renderReviewCard = vi.fn().mockResolvedValue({
      card_id: 'p1',
      ...faces('<p>Stored front</p>', '<p>Stored back</p>', '/fm/token/'),
      edit_href: '/decks/d1/notes/n1',
    });
    const target = await mountView(renderReviewCard);
    await shownFaces(target);
    expect(placeholder(target)).not.toBeNull();

    await reportShown(target, 'question');
    expect(placeholder(target)).toBeNull();
    expect(questionFrameWrapper(target).className).toContain('opacity-100');
  });

  it('shows no placeholder over the plain-text fallback when the faces fail to load', async () => {
    const renderReviewCard = vi.fn().mockRejectedValue(new Error('render failed'));
    const target = await mountView(renderReviewCard);
    expect(target.querySelector('[data-testid="review-render-notice"]')).not.toBeNull();
    expect(placeholder(target)).toBeNull();
  });
});
