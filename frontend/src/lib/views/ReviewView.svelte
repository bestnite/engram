<script lang="ts">
  import Page from '../components/ui/Page.svelte';
  import { onMount, tick } from 'svelte';
  import { t, localeStore } from '../i18n';
  import { fieldText, htmlToText } from '../format';
  import { apiClient, ApiClientError } from '../api';
  import type { ApiClient, AVTag, CardFace, DueCard, ExtraNewStatus, GradedAnswer, GradedFeedback, ReviewQueueResponse, ReviewRenderResponse } from '../api';
  import { toast } from '../components/ui/toast';
  import { typeset } from '../mathjax';
  import { enhanceShortcodes, stopShortcodePlayback } from '../shortcodes';
  import { htmlMayHaveMath } from '../mathjax/face-math';
  import { reviewShortcut, reviewSwipe, type ReviewShortcut } from '../review-shortcuts';
  import CardFrame, { type CardFrameKey } from '../components/CardFrame.svelte';
  import { REVIEW_FRONT_CSS, REVIEW_BACK_CSS, REVIEW_ANSWER_CSS, faceStyle } from '../card-frame';
  import { answerScrollTop, setAnswerScroll, storedAnswerScroll } from '../review-scroll';

  import Skeleton from '../components/ui/Skeleton.svelte';
  import Button from '../components/ui/Button.svelte';
  import Badge from '../components/ui/Badge.svelte';
  import Checkbox from '../components/ui/Checkbox.svelte';
  import HelpTip from '../components/ui/HelpTip.svelte';
  import { ArrowLeft, Check, CircleAlert, CircleCheckBig, CircleX, Eye, EyeOff, PartyPopper, Pause, Pencil, Plus, RefreshCw, Undo2, X } from '@lucide/svelte';
  import { withReturn } from '../return-to';
  import { navigate } from '../router';
  interface Props {
    client?: ApiClient;
    initialCards?: DueCard[];
    initialLoading?: boolean;
    initialError?: ApiClientError | Error | null;
    initialFeedback?: GradedFeedback | null;
    initialRevealedAnswerHTML?: string;
    // The render endpoint's two faces, carrying the note type's CSS, body class and media base. In production the path is
    // fetched from the render endpoint via $effect; these initial values are kept so the DOM-less server-side rendering tests
    // can pin "the face HTML reaches the frame and never the parent DOM".
    initialFrontFace?: CardFace | null;
    initialBackFace?: CardFace | null;
    /** Test injection: whether the answer face already shows the question (the render response's answer_includes_question). */
    initialAnswerIncludesQuestion?: boolean;
    /** Test injection: whether the faces already failed to load, so the fallback notice renders without a request. */
    initialRenderFailed?: boolean;
    initialEditHref?: string;
    /** Whether the self-graded card is already flipped (flipped by reveal() in production; the initial value overrides it in tests). */
    initialRevealed?: boolean;
    /** The undo record of the most recent submission (written by submit in production; the initial value overrides it in tests). */
    initialLastUndo?: { cardId: string; version: number; rating: number; wasNew?: boolean } | null;
  }

  let {
    client = apiClient,
    initialCards = [],
    initialLoading = true,
    initialError = null,
    initialFeedback = null,
    initialRevealedAnswerHTML = '',
    initialFrontFace = null,
    initialBackFace = null,
    initialAnswerIncludesQuestion = false,
    initialRenderFailed = false,
    initialEditHref = '',
    initialRevealed = false,
    initialLastUndo = null,
  }: Props = $props();

  // The server decides how a card is answered: `machine_graded` is the rule the submit path applies, and `answer_control`
  // names the template's answer control (null when it has none). The page switches between the four self-ratings, the
  // essay flow and the machine-graded flow on those two fields only, so a note type that matches no stock kind answers
  // like any other.
  /** The short answer control records the written answer and keeps the rating self-assessed. */
  const SHORT_ANSWER_CONTROL = 'short_answer';

  /** Counts the queued cards that have never been studied; every other state (learning, review, relearning) counts as a review card. */
  function countNew(queue: DueCard[]): number {
    return queue.filter((card) => card.state === 'new').length;
  }

  /**
   * The card faces an action response already rendered, keyed by card id. An action response carries only the next
   * card (or the undone card) plus that card's faces, so applying the cached entry when the card becomes current
   * skips a render request the server has already answered. A card without an entry falls back to the render endpoint.
   */
  const inlineRenders = new Map<string, ReviewRenderResponse>();

  // svelte-ignore state_referenced_locally
  let cards = $state<DueCard[]>(initialCards);
  // svelte-ignore state_referenced_locally
  let loading = $state(initialLoading);
  // svelte-ignore state_referenced_locally
  let error = $state<unknown>(initialError);
  // svelte-ignore state_referenced_locally
  let revealed = $state(initialRevealed);
  let submitting = $state(false);
  let newDone = $state(0);
  let reviewDone = $state(0);
  const done = $derived(newDone + reviewDone);
  // svelte-ignore state_referenced_locally
  let remaining = $state(initialCards.length);
  // The header splits the due count into new and review cards. An action response carries only one card, so the totals
  // come from the server: queue_size is the complete remaining queue and new_remaining the never-studied part of it.
  // The first load still receives the whole queue from GET /review/due and counts its new cards directly.
  // svelte-ignore state_referenced_locally
  let newRemaining = $state(countNew(initialCards));
  const reviewRemaining = $derived(remaining - newRemaining);
  let startedAt = Date.now();

  // Answer state of answer-type card types; the control lives in the frame and posts its value, the server grades it.
  // frameAnswer is the last value the frame posted; undefined means the learner has not answered yet.
  let frameAnswer = $state<GradedAnswer | undefined>(undefined);
  // Short-answer cards: the answer written before self-grading. The frame posts it as the control's value; after flipping
  // it is compared against the reference answer and archived together with the self-grade when scoring.
  let essayText = $state('');
  // svelte-ignore state_referenced_locally
  let feedback = $state<GradedFeedback | null>(initialFeedback);
  let pendingCards = $state<DueCard[]>([]);
  // The most recent submission in this session (card id, post-submission state version, rating): the review page uses it to offer "undo the last rating".
  // After a self-graded submission the screen flips to the next card at once with no result panel, so undo can only rely on this record; graded cards use the same record,
  // and the panel button and the header entry share it, avoiding two sets of state.
  // svelte-ignore state_referenced_locally
  let lastUndo = $state<{ cardId: string; version: number; rating: number; wasNew?: boolean } | null>(initialLastUndo);
  // svelte-ignore state_referenced_locally
  let revealedAnswerHTML = $state(initialRevealedAnswerHTML);
  let revealedAVTags = $state<AVTag[]>([]);
  // svelte-ignore state_referenced_locally
  let gradedRevealed = $state(initialRevealedAnswerHTML !== '');
  let needAnswer = $state(false);
  // The learner's own choice about the page jumping to the answer. It is read once at load: the toggle lives on the card
  // header, so this instance is the only writer while the page is open.
  let answerScrollEnabled = $state(storedAnswerScroll());

  // The render endpoint's card faces, one of the review page's HTML sinks. A null face means it has not been fetched yet,
  // in which case it falls back to plain text; the raw fields are never sent into the HTML sink as Markdown.
  // svelte-ignore state_referenced_locally
  let frontFace = $state<CardFace | null>(initialFrontFace);
  // svelte-ignore state_referenced_locally
  let backFace = $state<CardFace | null>(initialBackFace);
  // Whether fetching the current card's faces failed. Only then does the page print the field text itself: while the
  // faces are on their way the frames stay mounted and empty, so a card change never shows the unstyled text first.
  // svelte-ignore state_referenced_locally
  let renderFailed = $state(initialRenderFailed);
  // A frame is used for a face unless the faces failed to load or the loaded face is empty. Keeping the frame mounted
  // across cards keeps its document and runtime loaded, so the next card appears in one step.
  const frontInFrame = $derived(renderFailed ? false : frontFace === null || frontFace.html !== '');
  const backInFrame = $derived(renderFailed ? false : backFace === null || backFace.html !== '');
  // Whether the question frame has finished showing the current face (bound to CardFrame). Until the faces arrive and the
  // frame has run the face's scripts and typeset its math, a placeholder covers the question area and the frame stays
  // transparent, so the learner sees one transition instead of an empty box filling in piece by piece.
  let frontShown = $state(false);
  const frontPending = $derived(frontInFrame && (frontFace === null || !frontShown));
  // The question block keeps a floor height only while the frame has no face to measure. The frame reports the height of
  // the face it shows, so once the face is there the block takes exactly that height and reserves nothing the content
  // does not need; a floor rather than an added spacer keeps a face that reports early from making the card grow twice.
  const frontReserve = $derived(frontInFrame && frontFace === null);
  // Whether this card carries math on either face. The answer frame is mounted (and warmed) before the answer is shown, so
  // the 1.3 MB MathJax script loads while the learner reads the question instead of while the answer is being revealed.
  // The test is a string check for Anki's delimiters on the server-rendered faces: a false positive only costs the preload.
  const answerMayHaveMath = $derived(htmlMayHaveMath(frontFace?.html) || htmlMayHaveMath(backFace?.html));
  // Whether the answer frame is mounted yet. It is mounted once the question face is on screen: the frame document, its runtime
  // and its MathJax then arrive while the learner reads the question, and the first paint is not competing with them for a
  // slow connection. A reveal arms it as well, so a reveal that arrives before the question finished still has its frame.
  let answerFrameArmed = $state(false);
  // The current card's zero-based template ordinal, used for the frame body class `cardN` (N = ordinal + 1).
  let cardOrdinal = $state(0);
  // Whether the front template is a type-in placeholder without an answer spec. Such a card is self-rated like any other,
  // but its answer face compares the typed value, which only the server can do, so the reveal fetches that face again.
  // svelte-ignore state_referenced_locally
  let typeIn = $state(false);
  // Whether the answer face already shows the question. Anki's reviewer shows the answer side alone, so for such a card
  // the reveal hides the question face instead of keeping it above an answer that repeats it.
  // svelte-ignore state_referenced_locally
  let answerIncludesQuestion = $state(initialAnswerIncludesQuestion);
  // svelte-ignore state_referenced_locally
  let editHref = $state(initialEditHref);
  let renderToken = 0;

  // The top of the answer area of the current flow (self-graded answer, short-answer comparison, graded reveal): where the
  // page scrolls when the answer appears. The branches that bind it are exclusive, so one element holds it at a time.
  let answerStart = $state<HTMLElement | null>(null);

  $effect(() => {
    if (answerFrameArmed) return;
    // A card whose question is plain text has no frame to wait for, so the answer frame may start at once.
    if (!frontInFrame || frontShown) {
      answerFrameArmed = true;
      return;
    }
    // A frame that never reports `shown` must not lock the answer away.
    const timer = setTimeout(() => {
      answerFrameArmed = true;
    }, 1500);
    return () => clearTimeout(timer);
  });
  // The action bar of the current step, pinned to the viewport's bottom edge; the scroll rule treats the strip it covers as hidden.
  let actionBar = $state<HTMLElement | null>(null);

  // The bar holding the current step's buttons sticks to the viewport's bottom edge while the card is taller than the screen,
  // so a long face never pushes the buttons out of reach. A sticky element stays inside its parent, so each bar sits directly
  // in the block that also holds the face it acts on. The negative margins stretch its background to the card's padding
  // edges, and the gradient above it fades out the face scrolling underneath.
  const ACTION_BAR =
    'sticky bottom-0 z-10 -mx-6 px-6 sm:-mx-10 sm:px-10 pt-3 pb-[max(0.75rem,env(safe-area-inset-bottom))] bg-background ' +
    "before:pointer-events-none before:absolute before:inset-x-0 before:-top-4 before:h-4 before:bg-linear-to-t before:from-background before:to-transparent before:content-['']";

  // The `<base href>` prefix for the reveal and the graded-result answer frames. Those two responses carry the answer HTML but
  // no face object, so they bring their own base; the front and back frames read the base off the face the render sent.
  let revealedMediaBase = $state('');
  let feedbackMediaBase = $state('');

  const current = $derived(cards[0] || null);

  // The question frame keeps playing while the answer appears below it (or is hidden), so the answer frame's autoplay is
  // held until the question frame reports `autoplayed` for the face it now shows. The token changes on a new card, a new
  // question face, and a language change (the frame re-sends the face with translated labels), so an earlier report never
  // releases a later show. Raw state keeps the token's identity stable for the comparison.
  const frontVisit = $derived({ card: current, face: frontFace, locale: $localeStore });
  let frontAutoplayedFor = $state.raw<{ card: DueCard | null; face: CardFace | null; locale: string } | null>(null);
  const holdAnswerAutoplay = $derived(frontInFrame && frontAutoplayedFor !== frontVisit);

  // "One more round": when the queue is empty and the review scope happens to be a single deck, read today's new card quota; if there are still new cards beyond today's quota
  // the completion page offers an append entry. The daily new card cap is a study goal rather than a hard limit, and appending only applies to today and only to yourself.
  let extraStatus = $state<ExtraNewStatus | null>(null);
  // The quota request is in progress: the completion page waits for it to finish before appearing as a whole, otherwise "review complete" would flash first and the append form would be inserted afterwards.
  let extraLoading = $state(false);
  // The raw text of the input (a string): number inputs do not use bind:value, otherwise an empty string is coerced to null and there is nothing left to validate.
  let extraCount = $state('');
  let extraBusy = $state(false);
  let extraInvalid = $state(false);
  // The appendable cap: the smaller of the per-request cap and "how many new cards are left beyond today's quota".
  const extraMax = $derived(
    extraStatus ? Math.min(extraStatus.max_count, Math.max(extraStatus.new_available - extraStatus.new_left, 0)) : 0,
  );
  const showExtra = $derived(extraStatus !== null && !extraStatus.new_unlimited && extraStatus.suggested_count > 0);
  // The current card's answer flow, read off the due-card payload. The plain-text fallback takes the first field in
  // config order as the question side and the rest as the answer side, so the answer stays out of it before the reveal.
  const machineGraded = $derived(current?.machine_graded ?? false);
  const answerControl = $derived(current?.answer_control ?? null);
  const essay = $derived(answerControl === SHORT_ANSWER_CONTROL);
  // The question face is hidden, not unmounted, so the next card reuses its loaded frame.
  const questionHidden = $derived(revealed && !essay && answerIncludesQuestion);
  const frontFallback = $derived(current ? fieldValues(current).slice(0, 1) : []);
  const answerFallback = $derived(current ? fieldValues(current).slice(1) : []);
  // Edit entry: prefer the edit_href returned by the server's render; when it has not been fetched, join it per the canonical path.
  const fallbackEditHref = $derived(current ? `/decks/${current.deck_id}/notes/${current.note_id}` : '');

  /**
   * The note's field values in the note type's field order, for the plain-text fallback when the face HTML is missing.
   * The stored value is a field's HTML, and the parent page is not a sandbox, so it is reduced to text here: stored
   * markup is shown only inside the card frame and never printed as literal tags outside it.
   */
  function fieldValues(card: DueCard): string[] {
    const fields = card.fields || {};
    return card.field_order.flatMap((id) => {
      const value = fields[id];
      return value === undefined ? [] : [htmlToText(fieldText(value))];
    });
  }

  /** Fetch the current card's faces again after a failed render; a success clears the notice in loadRender. */
  function retryRender(): void {
    const card = current;
    if (!card) return;
    void loadRender(card, ++renderToken);
  }

  function resetAnswerState(): void {
    frameAnswer = undefined;
    essayText = '';
    needAnswer = false;
  }

  /**
   * The last value the frame posted for the answer control. The frame posts the same shapes the SPA used to submit
   * (a string, an option index, an index array, a boolean, or one string per blank/item), so this is exactly the
   * payload internal/answer decodes.
   */
  function currentAnswer(): GradedAnswer | undefined {
    return frameAnswer;
  }

  /**
   * Receives one `answer {value}` message from a card frame. The short-answer card's written answer is kept for the
   * reveal and the self-grade; every other control's value is what submission sends.
   */
  function onFrameAnswer(value: GradedAnswer): void {
    if (essay) {
      essayText = typeof value === 'string' ? value : '';
      return;
    }
    frameAnswer = value;
    needAnswer = false;
  }

  function selectedDecks(): string[] | undefined {
    const search = new URLSearchParams(window.location.search);
    const values = search.getAll('deck').flatMap((raw) => raw.split(',')).filter(Boolean);
    return values.length ? values : undefined;
  }

  /**
   * The tag scope in the address (`/review?deck=A&tag=x&tag=y`), carried back verbatim with the deck scope on every request.
   * Not split on commas: a tag itself may contain a comma.
   */
  function selectedTags(): string[] | undefined {
    const search = new URLSearchParams(window.location.search);
    const values = search.getAll('tag').map((raw) => raw.trim()).filter(Boolean);
    return values.length ? values : undefined;
  }

  // The tag scope shown in the header; changing scope makes the router rebuild this view (the query string is part of the route key), so reading it once at initialization is enough.
  // Server-side rendering (svelte/server in tests) has no window, so there is no address to read and it is treated as having no tags.
  const scopeTags = typeof window === 'undefined' ? [] : (selectedTags() ?? []);

  /** Show one render response's faces: the render endpoint and an action response's inline render share this shape. */
  function applyRender(response: ReviewRenderResponse): void {
    renderFailed = false;
    frontFace = response.front;
    backFace = response.back;
    cardOrdinal = response.ordinal ?? 0;
    typeIn = response.type_in ?? false;
    answerIncludesQuestion = response.answer_includes_question ?? false;
    editHref = response.edit_href;
  }

  /**
   * Fetch the current card's two faces. The token keeps an old request from overwriting the new card's content after a card change;
   * on failure it only discards the rich text and falls back to plain text, never interrupting the review flow.
   */
  async function loadRender(card: DueCard, token: number): Promise<void> {
    try {
      // The card face goes into the frame, so the request asks for frame-ready HTML and its media base.
      const response = await client.renderReviewCard(
        { card_id: card.card_id, deck: selectedDecks(), tags: selectedTags() },
        { frame: true },
      );
      if (token !== renderToken) return;
      applyRender(response);
    } catch {
      if (token !== renderToken) return;
      renderFailed = true;
      frontFace = null;
      backFace = null;
      cardOrdinal = 0;
      typeIn = false;
      answerIncludesQuestion = false;
      editHref = '';
    }
  }

  /**
   * Remember the faces an action response already rendered for the card it leaves on screen. The entry is looked up by
   * the current card's id, so a render cached for a different card is never applied. A response whose render failed
   * server-side carries no rendered_card, so nothing is remembered and that card falls back to the render endpoint.
   */
  function rememberInlineRender(response: { rendered_card?: ReviewRenderResponse | null }): void {
    const rendered = response.rendered_card;
    if (!rendered || !rendered.card_id || !rendered.front || !rendered.back) return;
    inlineRenders.set(rendered.card_id, rendered);
  }

  // A card change refetches the faces; the old card's content is cleared so the previous card's rich text is not shown
  // before the response arrives. A card an action response already rendered applies that render instead, so the common
  // path (the next card straight after a grade) costs no request. Every change still bumps renderToken, so a render
  // request left in flight for the previous card cannot overwrite this card's faces.
  $effect(() => {
    const card = current;
    const token = ++renderToken;
    renderFailed = false;
    frontFace = null;
    backFace = null;
    cardOrdinal = 0;
    typeIn = false;
    answerIncludesQuestion = false;
    editHref = '';
    essayText = '';
    frameAnswer = undefined;
    if (card) {
      const rendered = inlineRenders.get(card.card_id);
      if (rendered) {
        // One-shot: the entry is consumed here, so a later visit to the card renders it again against the then-current state.
        inlineRenders.delete(card.card_id);
        applyRender(rendered);
      } else {
        void loadRender(card, token);
      }
    }
    // A new card starts at the top of the page: its question is read from the beginning, and the previous card's scroll
    // offset says nothing about where this face's content sits.
    if (card) window.scrollTo({ top: 0 });
  });

  /**
   * Brings a newly shown answer into view (see review-scroll.ts for the rule). `start` is the top of the answer area;
   * `anchorTop` is the viewport y of the face's `#answer` element, or null when the flow has no anchor to jump to.
   *
   * The learner can turn this off, in which case revealing the answer must leave the page where it is: a long question
   * scrolled away makes the answer unreadable next to the question it belongs to. Starting a new card at the page top is
   * a separate move and is never affected by this choice.
   */
  function scrollToAnswer(start: HTMLElement | null, anchorTop: number | null): void {
    if (!answerScrollEnabled || !start) return;
    const top = answerScrollTop({
      anchorTop,
      startTop: start.getBoundingClientRect().top,
      scrollY: window.scrollY,
      viewportHeight: window.innerHeight,
      barHeight: actionBar?.getBoundingClientRect().height ?? 0,
    });
    if (top !== null) window.scrollTo({ top });
  }

  /**
   * The answer frame finished showing a face. The self-graded answer frame also shows an empty face while the answer is
   * still hidden, so that report is ignored. `#answer` decides only when the frame is the first thing in the answer area;
   * a short-answer card shows the learner's own answer above the reference, and jumping past it would hide it.
   */
  function onAnswerShown(report: { frame: HTMLIFrameElement; answerTop: number | null }, useAnchor: boolean): void {
    if (!revealed && !gradedRevealed) return;
    const anchorTop = useAnchor && report.answerTop !== null ? report.frame.getBoundingClientRect().top + report.answerTop : null;
    scrollToAnswer(answerStart ?? report.frame, anchorTop);
  }

  /** Returns the deck's public id when the review scope is exactly one deck; multiple decks and all decks return null ("one more round" works per single deck only). */
  function singleDeck(): string | null {
    const decks = selectedDecks();
    return decks?.length === 1 ? (decks[0] ?? null) : null;
  }

  /** Read the current deck's new card quota for today; when the scope is not a single deck or the read fails, no append entry is shown, without interrupting the completion page. */
  async function loadExtraNew(): Promise<void> {
    const deck = singleDeck();
    if (!deck) {
      extraStatus = null;
      return;
    }
    extraLoading = true;
    try {
      const status = await client.getExtraNew(deck, selectedTags() ?? []);
      extraStatus = status;
      extraCount = String(status.suggested_count);
      extraInvalid = false;
    } catch {
      extraStatus = null;
    } finally {
      extraLoading = false;
    }
  }

  /** Append new cards for today by the entered count, then refetch the queue on success so the new cards appear. */
  async function addExtraNew(): Promise<void> {
    const deck = singleDeck();
    if (!deck || !extraStatus || extraBusy) return;
    const count = Number(extraCount);
    if (extraCount.trim() === '' || !Number.isInteger(count) || count < 1 || count > extraMax) {
      extraInvalid = true;
      return;
    }
    extraInvalid = false;
    extraBusy = true;
    try {
      await client.addExtraNew(deck, count);
      extraStatus = null;
      await loadQueue();
    } catch (cause) {
      toast.error($t(cause instanceof ApiClientError && cause.isForbidden ? 'error.forbidden' : 'review.extra_new.failed'));
    } finally {
      extraBusy = false;
    }
  }

  async function loadQueue(): Promise<void> {
    loading = true;
    error = null;
    revealed = false;
    feedback = null;
    pendingCards = [];
    lastUndo = null;
    gradedRevealed = false;
    revealedAnswerHTML = '';
    inlineRenders.clear();
    resetAnswerState();
    try {
      const decks = selectedDecks();
      const tags = selectedTags();
      const query = decks ? { deck: decks, tag: tags, limit: 500 } : { tag: tags, limit: 500 };
      // One request opens the session: the queue plus the first card already rendered. On a slow connection that saves the
      // whole round trip the page would otherwise spend on the card it is about to show. A client without the combined entry
      // (a test double) keeps the queue-only path, and the card is rendered by the render endpoint as before.
      const start = client.startReview?.bind(client);
      const opened = start ? await start(query) : null;
      if (opened) {
        remaining = opened.queue_size;
        newRemaining = opened.new_remaining;
        cards = opened.cards.slice(0, 1);
        // Handing the render to the effect that watches the current card is what keeps this one request.
        rememberInlineRender(opened);
      } else {
        const response = await client.getDueCards(query);
        remaining = response.cards.length;
        newRemaining = countNew(response.cards);
        cards = response.cards.slice(0, 1);
      }
      startedAt = Date.now();
    } catch (cause) {
      error = cause;
    } finally {
      loading = false;
    }
  }

  async function rate(rating: number): Promise<void> {
    if (!current || submitting) return;
    submitting = true;
    error = null;
    try {
      const wasNew = current.state === 'new';
      const elapsed = Math.max(0, Date.now() - startedAt);
      const ratedCardId = current.card_id;
      const written = essay && essayText.trim() !== '' ? essayText : undefined;
      const response = await client.submitSelfReview({
        card_id: ratedCardId,
        rating,
        answer: written,
        expected_version: current.version,
        elapsed_ms: elapsed,
        deck: selectedDecks(),
        tags: selectedTags(),
      });
      rememberInlineRender(response);
      cards = response.cards.slice(0, 1);
      remaining = response.queue_size;
      newRemaining = response.new_remaining;
      if (wasNew) newDone += 1;
      else reviewDone += 1;
      // The screen has already flipped to the next card after self-grading: remember this submission so the header's "undo the last rating" becomes available.
      lastUndo = { cardId: ratedCardId, version: response.version, rating, wasNew };
      revealed = false;
      startedAt = Date.now();
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  /**
   * Reveal the back of a self-graded card. A type-in card compares the typed value with the expected text, and that
   * comparison is Anki's server-side rule, so its answer face is fetched again with the typed value. The rating stays
   * self-chosen: the typed value is only used to render the comparison and is never submitted as progress.
   */
  async function reveal(): Promise<void> {
    answerFrameArmed = true;
    if (revealed) return;
    revealed = true;
    const answer = frameAnswer;
    const card = current;
    if (!typeIn || !card || typeof answer !== 'string' || answer === '') return;
    const cardId = card.card_id;
    try {
      const response = await client.renderReviewCard(
        { card_id: cardId, deck: selectedDecks(), tags: selectedTags(), answer },
        { frame: true },
      );
      // The learner may have moved on while the request was in flight; a stale answer face must not replace the new card's.
      if (current?.card_id === cardId) backFace = response.back;
    } catch {
      // The pre-fetched answer face still shows the expected text, so a failed comparison keeps the card usable.
    }
  }

  /** Submit the raw answer and let the server grade it; the result panel keeps the answered card, and the card only changes when the user presses "continue". */
  async function submitGraded(): Promise<void> {
    if (!current || submitting) return;
    const ratedCard = current;
    const wasNew = ratedCard.state === 'new';
    const answerValue = currentAnswer();
    if (answerValue === undefined) {
      needAnswer = true;
      return;
    }
    needAnswer = false;
    submitting = true;
    error = null;
    try {
      const response = await client.submitGradedReview(
        {
          card_id: current.card_id,
          expected_version: current.version,
          elapsed_ms: Math.max(0, Date.now() - startedAt),
          deck: selectedDecks(),
          tags: selectedTags(),
          answer: answerValue,
        },
        // The graded answer face is rendered by the frame, so this response must carry frame-ready HTML.
        { frame: true },
      );
      // The response already rendered the next card; the entry stays cached until "continue" makes that card current.
      rememberInlineRender(response);
      pendingCards = response.cards;
      remaining = response.queue_size;
      newRemaining = response.new_remaining;
      feedback = response.feedback ?? null;
      feedbackMediaBase = response.feedback?.back?.media_base ?? backFace?.media_base ?? '';
      lastUndo = { cardId: ratedCard.card_id, version: response.version, rating: response.feedback?.rating ?? 0, wasNew };
      if (wasNew) newDone += 1;
      else reviewDone += 1;
      // The answer face goes into the frame; only the per-item breakdown stays here, so it is what gets typeset and enhanced.
      await tick();
      await typeset([answerStart]);
      enhanceShortcodes([answerStart]);
      // The verdict leads the result panel, so the panel's top is the target rather than an anchor inside the answer face.
      scrollToAnswer(answerStart, null);
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  /** Request the answer reveal (read-only); after revealing, the input control is disabled and only "grade 0 and continue" remains. */
  async function revealGraded(): Promise<void> {
    answerFrameArmed = true;
    if (!current || submitting) return;
    submitting = true;
    error = null;
    try {
      const response = await client.revealGradedAnswer(
        {
          card_id: current.card_id,
          deck: selectedDecks(),
          tags: selectedTags(),
        },
        // The revealed answer is a card face, so it is rendered by the frame.
        { frame: true },
      );
      revealedAnswerHTML = response.answer_html;
      revealedAVTags = response.back?.av_tags ?? [];
      revealedMediaBase = response.back?.media_base ?? backFace?.media_base ?? '';
      gradedRevealed = true;
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  /** Give up answering after the answer was revealed: the server records a self-grade as Again without grading. */
  async function giveUp(): Promise<void> {
    if (!current || submitting) return;
    const ratedCard = current;
    const wasNew = ratedCard.state === 'new';
    submitting = true;
    error = null;
    try {
      const response = await client.submitGradedReview(
        {
          card_id: current.card_id,
          expected_version: current.version,
          elapsed_ms: Math.max(0, Date.now() - startedAt),
          deck: selectedDecks(),
          tags: selectedTags(),
          action: 'give_up',
        },
        // The response's inline render of the next card enters the frame, so it must be frame-ready HTML.
        { frame: true },
      );
      rememberInlineRender(response);
      cards = response.cards.slice(0, 1);
      remaining = response.queue_size;
      newRemaining = response.new_remaining;
      // Giving up records a self-grade log as Again; the undo entry is available there as well.
      lastUndo = { cardId: ratedCard.card_id, version: response.version, rating: 1, wasNew };
      if (wasNew) newDone += 1;
      else reviewDone += 1;
      gradedRevealed = false;
      revealedAnswerHTML = '';
      resetAnswerState();
      startedAt = Date.now();
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  /**
   * Bury the current card: only the caller's own progress is written and no reviews rows are produced; the response carries the queue rebuilt for the same scope.
   * The server decides by reader, so readers of a shared deck can review on their own.
   */
  async function bury(): Promise<void> {
    await skipCurrent((cardId) => client.buryReview({ card_id: cardId, deck: selectedDecks(), tags: selectedTags() }));
  }

  /**
   * Suspend the current card: applies only to yourself (other people on a shared deck are unaffected); it can be un-suspended in the deck's note list.
   */
  async function suspend(): Promise<void> {
    await skipCurrent((cardId) => client.suspendReview({ card_id: cardId, deck: selectedDecks(), tags: selectedTags() }));
  }

  /** Shared by bury and suspend: after a successful request it swaps in the queue rebuilt by the server and resets this card's answer state. */
  async function skipCurrent(send: (cardId: string) => Promise<ReviewQueueResponse>): Promise<void> {
    if (!current || submitting) return;
    submitting = true;
    error = null;
    try {
      const response = await send(current.card_id);
      rememberInlineRender(response);
      cards = response.cards.slice(0, 1);
      remaining = response.queue_size;
      newRemaining = response.new_remaining;
      revealed = false;
      feedback = null;
      pendingCards = [];
      gradedRevealed = false;
      revealedAnswerHTML = '';
      resetAnswerState();
      startedAt = Date.now();
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  /**
   * Edit entry: jump to the edit_href returned by the server (joined from the canonical path when absent).
   * The review address, scope included, rides along as the return path, so the editor's own back and
   * cancel actions lead back here instead of to the deck page.
   */
  function gotoEdit(): void {
    const href = editHref || fallbackEditHref;
    // A client-side route change: the editor is a page of this app, so a full document reload would only
    // refetch the shell.
    if (href) navigate(withReturn(href, window.location.pathname + window.location.search));
  }

  /**
   * The result panel's "continue": switch to the next card prefetched in the grading response, producing no extra write request.
   * lastUndo is deliberately not cleared: after leaving the panel the header's "undo the last rating" stays usable (undoing the card just graded).
   */
  function continueNext(): void {
    cards = pendingCards.slice(0, 1);
    pendingCards = [];
    feedback = null;
    gradedRevealed = false;
    revealedAnswerHTML = '';
    resetAnswerState();
    startedAt = Date.now();
  }

  /**
   * Copy of the header undo button: it names the rating being undone. After a self-graded submission the screen has already flipped
   * to the next card, so saying only "undo" would make people think it undoes the current card.
   */
  function undoLabel(): string {
    const rating = lastUndo?.rating ?? 0;
    if (rating >= 1 && rating <= 4) {
      return $t('review.undo_last_rating', { rating: $t(`review.rating.${rating}`) });
    }
    return $t('review.undo_last');
  }

  /**
   * Undo the last submission's rating (self-graded and graded cards share this one entry): the server restores the progress and deletes that
   * review log. The response carries the same-scope queue counts, the undone card's faces and the undone card itself in cards, so the
   * restored card is shown even when the queue's due_at order does not put it first; undone_card_id still names it for callers that
   * need to locate the card themselves.
   *
   * The target is the card recorded in lastUndo, not the card currently on screen: after a self-graded submission the screen has already flipped to the next card.
   */
  async function undo(): Promise<void> {
    const target = lastUndo;
    if (!target || submitting) return;
    submitting = true;
    error = null;
    try {
      const response = await client.undoReview({
        card_id: target.cardId,
        deck: selectedDecks(),
        tags: selectedTags(),
        expected_version: target.version,
      });
      // The server puts the undone card itself in cards, so it is found even when the queue's due_at order does not put it first.
      rememberInlineRender(response);
      const restored = response.cards.find((card) => card.card_id === response.undone_card_id);
      if (restored) cards = [restored];
      remaining = response.queue_size;
      newRemaining = response.new_remaining;
      if (target.wasNew) newDone = Math.max(0, newDone - 1);
      else reviewDone = Math.max(0, reviewDone - 1);
      lastUndo = null;
      feedback = null;
      pendingCards = [];
      gradedRevealed = false;
      revealedAnswerHTML = '';
      resetAnswerState();
      startedAt = Date.now();
    } catch (cause) {
      error = cause;
    } finally {
      submitting = false;
    }
  }

  function verdictVariant(verdict: GradedFeedback['verdict']): 'success' | 'warning' | 'danger' {
    switch (verdict) {
      case 'correct':
        return 'success';
      case 'partial':
        return 'warning';
      default:
        return 'danger';
    }
  }

  function ratingClass(rating: number): string {
    switch (rating) {
      case 1:
        return 'bg-rose-50 text-rose-700 hover:bg-rose-100 border border-rose-200 dark:bg-rose-950/40 dark:text-rose-300 dark:border-rose-800/80';
      case 2:
        return 'bg-amber-50 text-amber-700 hover:bg-amber-100 border border-amber-200 dark:bg-amber-950/40 dark:text-amber-300 dark:border-amber-800/80';
      case 3:
        return 'bg-emerald-600 hover:bg-emerald-700 text-white border border-emerald-600 shadow-sm shadow-emerald-500/20 dark:bg-emerald-600 dark:hover:bg-emerald-500 font-semibold ring-2 ring-emerald-500/30';
      case 4:
        return 'bg-sky-50 text-sky-700 hover:bg-sky-100 border border-sky-200 dark:bg-sky-950/40 dark:text-sky-300 dark:border-sky-800/80';
      default:
        return 'bg-zinc-900 text-white dark:bg-zinc-100 dark:text-zinc-900';
    }
  }

  function isTypingTarget(target: EventTarget | null): boolean {
    return (
      target instanceof HTMLInputElement ||
      target instanceof HTMLTextAreaElement ||
      target instanceof HTMLSelectElement
    );
  }

  /** Whether focus is on a graded card's options. The choice options moved into the frame with the front face, so no
   * parent element can be a choice control and the answer is always "no". */
  function isChoiceTarget(_target: EventTarget | null): boolean {
    return false;
  }

  /**
   * Whether the focused control activates itself with Space or Enter. The window handler must leave those keys to a
   * button, link or checkbox in the page, otherwise the card reveals or submits instead of the control firing.
   */
  function isActivationTarget(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    return (
      target.closest(
        'button, a[href], input, select, textarea, summary, [role="button"], [role="checkbox"], [role="radio"], [role="switch"]',
      ) !== null
    );
  }

  /** The action shared by space/enter and swipe: a graded card requests the answer reveal, a self-graded card flips. */
  function applyReveal(): void {
    if (machineGraded) {
      if (!gradedRevealed) void revealGraded();
      return;
    }
    if (!revealed) void reveal();
  }

  /**
   * Maps one key decision onto the page's side effects. The key can come from the window (focus anywhere in the parent page:
   * options, buttons, dialogs) or from the frame (focus inside the card face); only the flags describing the focus differ, the
   * decision itself stays in review-shortcuts.ts. The decision is returned so the window handler can prevent the browser
   * default of a key the page handled.
   */
  function handleShortcut(
    key: string,
    modifiers: { alt: boolean; ctrl: boolean; meta: boolean },
    focus: { typing: boolean; choosing: boolean; composing: boolean; repeat: boolean },
  ): ReviewShortcut {
    const action = reviewShortcut(key, modifiers, {
      ...focus,
      feedback: feedback !== null,
      machineGraded,
      gradedRevealed,
      revealed,
      canUndo: lastUndo !== null,
    });
    switch (action.kind) {
      case 'ignore':
        return action;
      case 'swallow':
        // On a graded card awaiting an answer, 1–4 are disabled but the key is still swallowed, so the browser does not treat the digit as a hotkey.
        return action;
      case 'continue':
        continueNext();
        return action;
      case 'reveal':
        applyReveal();
        return action;
      case 'submit':
        void submitGraded();
        return action;
      case 'give_up':
        void giveUp();
        return action;
      case 'rate':
        void rate(action.rating);
        return action;
      case 'bury':
        void bury();
        return action;
      case 'suspend':
        void suspend();
        return action;
      case 'edit':
        gotoEdit();
        return action;
      case 'undo':
        void undo();
        return action;
    }
  }

  function onKeydown(event: KeyboardEvent): void {
    // Space and Enter belong to the focused control: a header button, link or checkbox activates itself, and the page
    // must not reveal or submit the card instead.
    if ((event.key === ' ' || event.key === 'Enter') && isActivationTarget(event.target)) return;
    const action = handleShortcut(
      event.key,
      { alt: event.altKey, ctrl: event.ctrlKey, meta: event.metaKey },
      {
        typing: isTypingTarget(event.target),
        choosing: isChoiceTarget(event.target),
        // keyCode 229 is the fallback signal in some browsers that do not set isComposing during composition.
        composing: event.isComposing || event.keyCode === 229,
        repeat: event.repeat,
      },
    );
    // Every decision but `ignore` says the page took the key, so its browser default must not also run.
    if (action.kind !== 'ignore') event.preventDefault();
  }

  /**
   * A key pressed inside the card face. The frame withholds keys typed into an answer control, except Enter in a
   * single-line input, which it forwards as the graded card's submit key. Choice options now live in the frame too, so
   * no parent-side focus flag applies here.
   */
  function onFrameKey(message: CardFrameKey): void {
    handleShortcut(
      message.key,
      { alt: message.alt, ctrl: message.ctrl, meta: message.meta },
      { typing: false, choosing: false, composing: false, repeat: false },
    );
  }

  // Phone swipe: when the touch lands on an input control/button/link it is not treated as a swipe.
  let touchStartX = 0;
  let touchStartY = 0;
  let tracking = false;

  function interactiveTarget(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    const tag = target.tagName;
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || tag === 'BUTTON' || tag === 'A';
  }

  function onTouchStart(event: TouchEvent): void {
    const touch = event.touches[0];
    if (event.touches.length !== 1 || !touch || interactiveTarget(event.target)) {
      tracking = false;
      return;
    }
    tracking = true;
    touchStartX = touch.clientX;
    touchStartY = touch.clientY;
  }

  function onTouchEnd(event: TouchEvent): void {
    const touch = event.changedTouches[0];
    if (!tracking || event.changedTouches.length !== 1 || !touch) {
      tracking = false;
      return;
    }
    tracking = false;
    const action = reviewSwipe(touch.clientX - touchStartX, touch.clientY - touchStartY, {
      feedback: feedback !== null,
      machineGraded,
      gradedRevealed,
      revealed,
    });
    if (action.kind === 'reveal') applyReveal();
    else if (action.kind === 'rate') void rate(action.rating);
  }

  // The quota is only read when the queue is empty (loading finished, no error); it is cleared while there are cards, so the next empty queue does not flash an old number first.
  $effect(() => {
    if (loading || error) return;
    if (current) {
      extraStatus = null;
      return;
    }
    void loadExtraNew();
  });

  onMount(() => {
    void loadQueue();
    window.addEventListener('keydown', onKeydown);
    return () => {
      window.removeEventListener('keydown', onKeydown);
      // Speech and audio started from this card must not outlive the page that shows it.
      stopShortcodePlayback();
    };
  });
</script>

<svelte:head><title>{$t('review.title')} · {$t('app.name')}</title></svelte:head>
<!-- Covers the question area while its face is on the way; laid over the frame so the swap does not move the layout. -->
{#snippet facePlaceholder()}
  {#if frontPending}
    <div class="pointer-events-none absolute inset-x-0 top-0">
      <Skeleton testId="review-face-loading" label={$t('review.loading')} lines={2} />
    </div>
  {/if}
{/snippet}

<Page as="section">
  <!-- The review page has no app bar: a long card needs the height. The title stays for assistive technology only, and the
       row keeps the queue status on the left and the way out on the right. -->
  <h1 class="sr-only">{$t('review.title')}</h1>
  <div class="mb-5 flex items-start justify-between gap-3">
    <div class="flex min-w-0 flex-wrap items-center gap-2">
      <div
        class="inline-flex items-center gap-2.5 px-3.5 py-1.5 rounded-full bg-white dark:bg-zinc-900 border border-border shadow-xs text-xs font-medium text-muted-foreground"
        aria-live="polite"
      >
        <!-- The pulse marks the due queue as a whole, not one half of the split: it stays whether or not any new cards are left. -->
        <span class="w-2 h-2 shrink-0 rounded-full bg-blue-500 animate-pulse"></span>
        <!-- A new count of zero is hidden instead of shown as "new 0": the review count already reports the whole due total. -->
        {#if newRemaining > 0}
          <span class="inline-flex items-center gap-1.5" data-testid="review-due-new">
            <span>{$t('review.due_new')}</span>
            <strong class="font-mono text-foreground text-sm">{newRemaining}</strong>
          </span>
          <span class="w-1 h-3 border-r border-input"></span>
        {/if}
        <span class="inline-flex items-center gap-1.5" data-testid="review-due-review">
          <span>{$t('review.due_review')}</span>
          <strong class="font-mono text-foreground text-sm">{reviewRemaining}</strong>
        </span>
        <span class="w-1 h-3 border-r border-input"></span>
        <span class="text-muted-foreground" data-testid="review-session-done">
          {$t('review.done', { new: newDone, review: reviewDone })}
        </span>
      </div>
      <!-- Undo the last rating: a self-graded submission has no result panel, so the entry lives here; it is hidden while the graded card's panel is open, avoiding two entries. -->
      {#if lastUndo && !feedback}
        <Button variant="outline" size="sm" testId="review-undo-last" disabled={submitting} onclick={() => void undo()}>
          <Undo2 class="size-3.5" aria-hidden="true" />
          <span>{undoLabel()}</span>
        </Button>
      {/if}
      {#if scopeTags.length}
        <div class="flex flex-wrap items-center gap-1" data-testid="review-scope-tags">
          <span class="text-xs text-muted-foreground">{$t('review.tag_scope')}</span>
          {#each scopeTags as tag (tag)}
            <span class="inline-flex h-5 max-w-full items-center truncate rounded-full border border-border px-2 text-xs text-muted-foreground">{tag}</span>
          {/each}
        </div>
      {/if}
    </div>
    <!-- On a narrow screen the label gives way to the status row; the icon keeps the link's name through aria-label. -->
    <a
      href="/"
      class="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-md px-2.5 text-[13px] text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
      aria-label={$t('sidebar.exit_review')}
      data-testid="review-exit"
    >
      <X class="size-4" aria-hidden="true" />
      <span class="hidden sm:inline">{$t('sidebar.exit_review')}</span>
    </a>
  </div>
  <div
    class="card-elevated min-h-72 p-6 sm:p-10 rounded-2xl flex flex-col justify-center touch-manipulation select-none"
    role="group"
    aria-label={$t('review.title')}
    ontouchstart={onTouchStart}
    ontouchend={onTouchEnd}
  >
    {#if loading}
      <Skeleton testId="review-loading" label={$t('review.loading')} lines={2} />
    {:else if error}
      <div class="text-center space-y-4 py-6" data-testid="review-error">
        <p class="text-rose-700 dark:text-rose-300 font-medium">{error instanceof ApiClientError ? $t('error.' + (error.isConflict ? 'conflict' : error.isUnauthorized ? 'unauthorized' : error.isForbidden ? 'forbidden' : error.isNetworkError ? 'network' : 'unknown')) : $t('review.failed')}</p>
        <Button variant="outline" size="lg" testId="review-retry" onclick={() => void loadQueue()}>
          <RefreshCw class="size-4" aria-hidden="true" />
          <span>{$t('common.retry')}</span>
        </Button>
      </div>
    {:else if !current && extraLoading}
      <Skeleton testId="review-extra-loading" label={$t('review.loading')} lines={2} />
    {:else if !current}
      <div class="text-center py-10" data-testid="review-empty">
        <!-- A session that just cleared its queue gets a celebration; one that opened onto an empty queue only a quiet check mark. -->
        <div class="mx-auto mb-4 flex size-12 items-center justify-center rounded-full bg-emerald-50 text-emerald-600 dark:bg-emerald-950/40 dark:text-emerald-400">
          {#if done > 0}
            <PartyPopper class="size-6" aria-hidden="true" />
          {:else}
            <CircleCheckBig class="size-6" aria-hidden="true" />
          {/if}
        </div>
        <p class="text-lg font-medium text-foreground/90">{$t('review.empty')}</p>
        {#if showExtra && extraStatus}
          <form
            class="mx-auto mt-6 max-w-sm space-y-3 rounded-xl border border-border p-4 text-left"
            data-testid="review-extra-new"
            novalidate
            onsubmit={(event) => {
              event.preventDefault();
              void addExtraNew();
            }}
          >
            <p class="text-sm text-foreground">{$t('review.extra_new.goal_done', { count: extraStatus.new_used })}</p>
            <div class="flex items-end gap-2">
              <div class="min-w-0 flex-1">
                <div class="flex items-baseline justify-between gap-2">
                  <label class="text-sm font-medium text-foreground" for="review-extra-count">{$t('review.extra_new.count_label')}</label>
                  <span id="review-extra-hint" class="text-xs text-muted-foreground">{$t('review.extra_new.hint', { count: extraMax })}</span>
                </div>
                <input
                  id="review-extra-count"
                  type="number"
                  min="1"
                  max={extraMax}
                  step="1"
                  inputmode="numeric"
                  data-testid="review-extra-count"
                  value={extraCount}
                  oninput={(event) => {
                    extraCount = event.currentTarget.value;
                    extraInvalid = false;
                  }}
                  aria-invalid={extraInvalid}
                  aria-describedby="review-extra-hint"
                  class="field-input mt-1.5 block w-full text-sm"
                />
              </div>
              <Button type="submit" testId="review-extra-submit" loading={extraBusy}><Plus class="size-4" aria-hidden="true" /><span>{$t('review.extra_new.submit')}</span></Button>
            </div>
            {#if extraInvalid}
              <p class="text-xs text-destructive-foreground" role="alert" data-testid="review-extra-invalid">{$t('review.extra_new.invalid', { max: extraMax })}</p>
            {/if}
          </form>
        {/if}
        <a class="mt-4 inline-flex items-center gap-1 text-sm text-blue-600 dark:text-blue-400 hover:underline font-medium" href="/">
          <ArrowLeft class="size-4" aria-hidden="true" />
          <span>{$t('review.home')}</span>
        </a>
      </div>
    {:else}
      <!-- One rhythm for every answer flow: the toggle row, the question, the answer and the action bar sit 16px apart, and a
           divider with a 16px lead separates the answer from the question above it. A one-line card then reads question,
           16px, divider, 16px, answer, so the answer stays next to the question it belongs to. -->
      <article data-testid="review-card" data-card-id={current.card_id} class="space-y-4">
        <div class="flex items-center justify-between gap-3 pb-3 border-b border-border">
          <label class="flex items-center gap-2 -my-1 py-1 cursor-pointer">
            <Checkbox
              bind:checked={answerScrollEnabled}
              testId="review-scroll-toggle"
              label={$t('review.scroll_to_answer')}
              onCheckedChange={(next) => setAnswerScroll(next)}
            />
            <span class="text-xs text-muted-foreground">{$t('review.scroll_to_answer')}</span>
          </label>
          <button
            type="button"
            onclick={gotoEdit}
            data-testid="review-edit"
            class="text-xs text-muted-foreground hover:text-foreground hover:bg-muted px-2.5 py-1 rounded-md transition-colors inline-flex items-center gap-1.5 cursor-pointer border border-input"
          >
            <Pencil class="size-3.5" aria-hidden="true" />
            <span>{$t('review.edit')}</span>
          </button>
        </div>

        {#if renderFailed}
          <div
            class="flex flex-col gap-3 rounded-lg border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-700 dark:bg-amber-950 dark:text-amber-100"
            role="alert"
            data-testid="review-render-notice"
          >
            <span>{$t('review.render_failed')}</span>
            <Button variant="outline" size="sm" testId="review-render-retry" onclick={retryRender}>
              <RefreshCw class="size-4" aria-hidden="true" />
              <span>{$t('review.render_retry')}</span>
            </Button>
          </div>
        {/if}

        {#if !machineGraded}
          <div class={questionHidden ? 'hidden' : frontReserve ? 'relative min-h-24' : 'relative'} data-testid="review-front">
            {#if frontInFrame}
              {@render facePlaceholder()}
              <div class="transition-opacity duration-200 {frontPending ? 'opacity-0' : 'opacity-100'}">
                <CardFrame
                  html={frontFace?.html ?? ''}
                  css={faceStyle(REVIEW_FRONT_CSS, frontFace?.css)}
                  bodyClass={frontFace?.body_class ?? 'card'}
                  side="question"
                  mediaBase={frontFace?.media_base ?? ''}
                  autoplay={frontFace?.autoplay ?? false}
                  onautoplayed={() => (frontAutoplayedFor = frontVisit)}
                  avTags={frontFace?.av_tags ?? []}
                  ordinal={cardOrdinal}
                  title={$t('note_preview.front')}
                  onkey={onFrameKey}
                  onanswer={onFrameAnswer}
                  bind:shown={frontShown}
                />
              </div>
            {:else}
              <!-- The same 1.2rem the face uses, so a failed render is no larger than a working one; see REVIEW_TYPE_SCALE in
                   lib/card-frame.ts. -->
              <div class="text-[1.2rem] whitespace-pre-wrap break-words leading-relaxed">
                {#each frontFallback as value, index (index)}<div>{value}</div>{/each}
              </div>
            {/if}
          </div>
          {#if !essay}
            <!-- The answer frame is mounted with the question and stays hidden and empty until the reveal: its document and
                 runtime are then already loaded, so the answer appears at once instead of after a frame load. The face is
                 sent only on reveal, so its audio does not start early. -->
            <div
              bind:this={answerStart}
              class={!revealed ? 'hidden' : questionHidden ? '' : 'border-t border-input pt-4'}
              data-testid={revealed ? 'review-answer' : undefined}
            >
              {#if backInFrame}
                {#if answerFrameArmed}
                  <CardFrame
                    html={revealed ? (backFace?.html ?? '') : ''}
                    css={faceStyle(REVIEW_BACK_CSS, backFace?.css)}
                    bodyClass={backFace?.body_class ?? 'card'}
                    ordinal={cardOrdinal}
                    side="answer"
                    mediaBase={backFace?.media_base ?? ''}
                    autoplay={backFace?.autoplay ?? false}
                    holdAutoplay={holdAnswerAutoplay}
                    avTags={revealed ? (backFace?.av_tags ?? []) : []}
                    prewarm={answerMayHaveMath}
                    title={$t('note_preview.back')}
                    onkey={onFrameKey}
                    onshown={(report) => onAnswerShown(report, true)}
                  />
                {/if}
              {:else if revealed}
                <div class="text-lg whitespace-pre-wrap break-words leading-relaxed">
                  {#each answerFallback as value, index (index)}<div>{value}</div>{/each}
                </div>
              {/if}
            </div>
          {/if}
          {#if revealed}
            {#if essay}
              <!-- Short-answer card: first show the answer the learner wrote (plain text, not into the HTML sink), then the reference answer for comparison. -->
              <div bind:this={answerStart} class="space-y-4">
                {#if essayText.trim() !== ''}
                  <div class="border-t border-input pt-4" data-testid="review-essay-given">
                    <div class="text-xs text-zinc-500 mb-1">{$t('review.graded.given')}</div>
                    <div class="text-lg whitespace-pre-wrap break-words leading-relaxed">{essayText}</div>
                  </div>
                {/if}
                <div class="border-t border-input pt-4" data-testid="review-answer">
                  <div class="text-xs text-zinc-500 mb-1">{$t('review.essay.reference')}</div>
                  {#if backFace && backFace.html}
                    <CardFrame
                      html={backFace.html}
                      css={faceStyle(REVIEW_BACK_CSS, backFace.css)}
                      bodyClass={backFace.body_class}
                      ordinal={cardOrdinal}
                      side="answer"
                      mediaBase={backFace.media_base}
                      autoplay={backFace.autoplay ?? false}
                      holdAutoplay={holdAnswerAutoplay}
                      avTags={backFace.av_tags ?? []}
                      title={$t('note_preview.back')}
                      onkey={onFrameKey}
                      onshown={(report) => onAnswerShown(report, false)}
                    />
                  {:else if answerFallback.length}
                    <div class="text-lg whitespace-pre-wrap break-words leading-relaxed">
                      {#each answerFallback as value, index (index)}<div>{value}</div>{/each}
                    </div>
                  {:else}
                    <p class="text-sm text-muted-foreground" data-testid="review-essay-no-reference">{$t('review.essay.no_reference')}</p>
                  {/if}
                </div>
              </div>
            {/if}
            <div bind:this={actionBar} class="{ACTION_BAR} space-y-2" data-testid="review-action-bar">
              <!-- How to choose among the four ratings goes into a popover: keeping four explanations on every card takes too much space, and one click when unsure is enough. -->
              <div class="flex items-center gap-1 text-xs text-muted-foreground">
                <span>{$t('review.ratings')}</span>
                <HelpTip testId="review-ratings-help" label={$t('help.review.ratings_label')} text={$t('help.review.ratings')} />
              </div>
              <!-- Four columns on every width: a pinned bar of two rows would cover twice the face on a phone. -->
              <div class="grid grid-cols-4 gap-2 sm:gap-3" aria-label={$t('review.ratings')}>
                {#each [1, 2, 3, 4] as rating}
                  <button
                    type="button"
                    disabled={submitting}
                    onclick={() => void rate(rating)}
                    class="min-h-12 py-2 px-1 sm:px-3 rounded-xl font-medium transition-all btn-press disabled:opacity-50 cursor-pointer text-center {ratingClass(rating)}"
                    data-rating={rating}
                  >
                    <span class="block text-sm font-semibold">{$t(`review.rating.${rating}`)}</span>
                  </button>
                {/each}
              </div>
            </div>
          {:else}
            <div bind:this={actionBar} class={ACTION_BAR} data-testid="review-action-bar">
              <button
                type="button"
                data-testid="review-reveal"
                class="w-full min-h-12 inline-flex items-center justify-center gap-2 rounded-xl bg-zinc-900 text-white hover:bg-zinc-800 dark:bg-zinc-100 dark:text-zinc-900 dark:hover:bg-zinc-200 font-semibold transition-all btn-press shadow-sm cursor-pointer"
                onclick={() => void reveal()}
              >
                <Eye class="size-4" aria-hidden="true" />
                <span>{$t('review.show_answer')}</span>
              </button>
            </div>
          {/if}
        {:else}
          <!-- The answer card's prompt stays on top in all three states — answering, answer revealed, grading result — with the answer below
               behind a divider, so the learner does not have to recall the original question while reading the answer. -->
          <div class="space-y-4">
            <div class={frontReserve ? 'relative min-h-24' : 'relative'} data-testid="review-graded-prompt">
              {#if frontInFrame}
                {@render facePlaceholder()}
                <div class="transition-opacity duration-200 {frontPending ? 'opacity-0' : 'opacity-100'}">
                  <CardFrame
                    html={frontFace?.html ?? ''}
                    css={faceStyle(REVIEW_FRONT_CSS, frontFace?.css)}
                    bodyClass={frontFace?.body_class ?? 'card'}
                    ordinal={cardOrdinal}
                    side="question"
                    mediaBase={frontFace?.media_base ?? ''}
                    autoplay={frontFace?.autoplay ?? false}
                    onautoplayed={() => (frontAutoplayedFor = frontVisit)}
                    avTags={frontFace?.av_tags ?? []}
                    title={$t('note_preview.front')}
                    onkey={onFrameKey}
                    onanswer={onFrameAnswer}
                    bind:shown={frontShown}
                  />
                </div>
              {:else}
                <!-- The same 1.2rem the face uses, so a failed render is no larger than a working one; see REVIEW_TYPE_SCALE in
                     lib/card-frame.ts. -->
                <div class="text-[1.2rem] whitespace-pre-wrap break-words leading-relaxed">
                  {#each frontFallback as value, index (index)}<div>{value}</div>{/each}
                </div>
              {/if}
            </div>
            <!-- The answer frame is mounted with the prompt and stays hidden and empty until the answer is shown. Its document,
                 its runtime and — with `prewarm` — its MathJax are then already loaded, so the revealed answer and the grading
                 result below it both appear at once instead of after a frame load. The face is sent only when it is shown, so
                 its audio does not start early, and the same frame serves both states: revealing and grading never mount a
                 second document. -->
            <div
              bind:this={answerStart}
              class={gradedRevealed || feedback ? 'space-y-4 border-t border-input pt-4' : 'hidden'}
              data-testid={feedback ? 'review-graded-result' : gradedRevealed ? 'review-graded-revealed' : undefined}
            >
              {#if feedback}
                <div class="flex items-center justify-between">
                  <Badge variant={verdictVariant(feedback.verdict)} class="gap-1.5 px-3 py-1 text-sm font-semibold" testId="review-graded-verdict">
                    {#if feedback.verdict === 'correct'}
                      <CircleCheckBig class="size-4 text-emerald-600 dark:text-emerald-400" strokeWidth={2.5} aria-hidden="true" />
                    {:else if feedback.verdict === 'partial'}
                      <CircleAlert class="size-4 text-amber-600 dark:text-amber-400" strokeWidth={2.5} aria-hidden="true" />
                    {:else}
                      <CircleX class="size-4 text-rose-600 dark:text-rose-400" strokeWidth={2.5} aria-hidden="true" />
                    {/if}
                    <span>{$t(`review.graded.${feedback.verdict}`)}</span>
                  </Badge>
                  <Badge testId="review-graded-score" class="px-2.5 py-1 font-mono">
                    {$t('review.graded.score')} · {Math.round(feedback.score * 100)}%
                  </Badge>
                </div>
              {/if}
              <div>
                <div class="text-xs text-zinc-500 mb-1">{$t('review.graded.answer')}</div>
                {#if feedback?.breakdown && feedback.breakdown.length}
                  <!-- Per-item grading: marks every item as remembered (✓) or missed (✗) in item order. The items replace the answer
                       face, so the resident frame above shows nothing and is not rendered at all. -->
                  <ul class="space-y-1.5 text-lg" data-testid="review-graded-breakdown">
                    {#each feedback.breakdown as item, index (index)}
                      <li class="flex items-start gap-2" data-testid="review-graded-breakdown-item" data-correct={item.correct}>
                        {#if item.correct}
                          <Check class="mt-1.5 size-4 shrink-0 text-emerald-600 dark:text-emerald-400" strokeWidth={3} aria-label={$t('review.graded.correct')} />
                        {:else}
                          <X class="mt-1.5 size-4 shrink-0 text-rose-600 dark:text-rose-400" strokeWidth={3} aria-label={$t('review.graded.incorrect')} />
                        {/if}
                        <div class="min-w-0 break-words font-medium [&_p]:m-0">
                          {#if item.canonical !== undefined}
                            <span class="text-xs text-muted-foreground mr-1.5" data-testid="review-graded-canonical-label">{$t('review.graded.canonical_label')}:</span>
                            <span>{item.canonical}</span>
                            {#if item.alternatives && item.alternatives.length > 0}
                              <span class="ml-2 text-sm font-normal text-muted-foreground" data-testid="review-graded-alternatives">
                                ({$t('review.graded.also_accepted')}: {item.alternatives.join(' / ')})
                              </span>
                            {/if}
                          {:else}
                            {@html item.answer_html}
                          {/if}
                        </div>
                      </li>
                    {/each}
                  </ul>
                {:else}
                  <!-- The reveal response and the grade response both carry the answer HTML but no guaranteed face object; the
                       note type is the card's own, so its back face supplies the fallback CSS and body class the frame needs. -->
                  <div data-testid="review-graded-answer">
                    {#if answerFrameArmed}
                      <CardFrame
                        html={!gradedRevealed && !feedback ? '' : feedback ? (feedback.back?.html ?? feedback.answer_html) : revealedAnswerHTML}
                        css={faceStyle(feedback ? REVIEW_ANSWER_CSS : REVIEW_BACK_CSS, feedback ? (feedback.back?.css ?? backFace?.css) : backFace?.css)}
                        bodyClass={feedback ? (feedback.back?.body_class ?? backFace?.body_class ?? 'card') : (backFace?.body_class ?? 'card')}
                        ordinal={cardOrdinal}
                        side="answer"
                        mediaBase={feedback ? feedbackMediaBase : revealedMediaBase}
                        autoplay={feedback ? (feedback.back?.autoplay ?? backFace?.autoplay ?? false) : (backFace?.autoplay ?? false)}
                        holdAutoplay={holdAnswerAutoplay}
                        avTags={feedback ? (feedback.back?.av_tags ?? []) : revealedAVTags}
                        prewarm={answerMayHaveMath}
                        title={$t('note_preview.back')}
                        onkey={onFrameKey}
                        onshown={(report) => onAnswerShown(report, !feedback)}
                      />
                    {/if}
                  </div>
                {/if}
              </div>
              {#if feedback}
                {#if feedback.given}
                  <div class="text-sm text-muted-foreground"><span class="text-xs text-zinc-500">{$t('review.graded.given')}</span> · {feedback.given}</div>
                {/if}
                {#if feedback.parsed}
                  <div class="text-sm text-muted-foreground"><span class="text-xs text-zinc-500">{$t('review.graded.parsed')}</span> · {feedback.parsed}</div>
                {/if}
                <div class="text-sm text-zinc-500" data-testid="review-graded-rating">{$t('review.graded.rating')} · {$t(`review.rating.${feedback.rating}`)}</div>
                <div bind:this={actionBar} class="{ACTION_BAR} flex gap-3" data-testid="review-action-bar">
                  <button type="button" class="flex-1 min-h-12 rounded-xl bg-zinc-900 text-white dark:bg-zinc-100 dark:text-zinc-900 font-semibold hover:bg-zinc-800 dark:hover:bg-zinc-200 transition-colors btn-press cursor-pointer" onclick={continueNext} data-testid="review-graded-continue">{$t('review.graded.continue')}</button>
                  <button type="button" disabled={submitting} class="flex-1 min-h-12 rounded-xl border border-input hover:bg-muted font-medium disabled:opacity-50 transition-colors btn-press cursor-pointer" onclick={() => void undo()} data-testid="review-undo">{$t('review.undo')}</button>
                </div>
              {:else if gradedRevealed}
                <div bind:this={actionBar} class={ACTION_BAR} data-testid="review-action-bar">
                  <button type="button" disabled={submitting} class="w-full min-h-12 rounded-xl border border-rose-300 dark:border-rose-900 text-rose-700 dark:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-950/40 font-medium disabled:opacity-50 transition-colors btn-press cursor-pointer" onclick={() => void giveUp()} data-testid="review-graded-give-up">{$t('review.graded.give_up')}</button>
                </div>
              {/if}
            </div>
            {#if !gradedRevealed && !feedback}
              <div bind:this={actionBar} class="{ACTION_BAR} space-y-3" data-testid="review-action-bar">
                <!-- The answer control itself is part of the frame's front face: its markup comes from the server and it posts `answer {value}`.
                     The submit and reveal buttons stay here so the graded flow and its shortcuts keep one owner. -->
                {#if needAnswer}
                  <p class="text-sm text-rose-700 dark:text-rose-300" data-testid="review-graded-need-answer">{$t('review.graded.need_answer')}</p>
                {/if}
                <div class="flex gap-3">
                  <button type="button" disabled={submitting} class="flex-1 min-h-12 inline-flex items-center justify-center gap-2 rounded-xl bg-zinc-900 text-white dark:bg-zinc-100 dark:text-zinc-900 font-semibold hover:bg-zinc-800 dark:hover:bg-zinc-200 disabled:opacity-50 transition-colors btn-press cursor-pointer" onclick={() => void submitGraded()} data-testid="review-graded-submit"><Check class="size-4" aria-hidden="true" /><span>{$t('review.graded.submit')}</span></button>
                  <button type="button" disabled={submitting} class="flex-1 min-h-12 inline-flex items-center justify-center gap-2 rounded-xl border border-input hover:bg-muted font-medium disabled:opacity-50 transition-colors btn-press cursor-pointer" onclick={() => void revealGraded()} data-testid="review-graded-reveal"><Eye class="size-4" aria-hidden="true" /><span>{$t('review.graded.show_answer')}</span></button>
                </div>
              </div>
            {/if}
          </div>
        {/if}

        {#if !feedback}
          <div class="pt-4 border-t border-border flex items-center text-xs text-muted-foreground">
            <div class="flex items-center gap-2">
              <Button variant="outline" size="sm" testId="review-bury" disabled={submitting} onclick={() => void bury()}>
                <EyeOff class="size-3.5" aria-hidden="true" />
                <span>{$t('review.bury')}</span>
              </Button>
              <Button variant="outline" size="sm" testId="review-suspend" disabled={submitting} onclick={() => void suspend()}>
                <Pause class="size-3.5" aria-hidden="true" />
                <span>{$t('review.suspend')}</span>
              </Button>
              <!-- The difference between the two buttons goes into a popover: keeping a whole sentence at the bottom of every card is too conspicuous, and one click the first time it is unclear is enough. -->
              <HelpTip testId="review-bury-hint" label={$t('help.review.bury_label')} text={$t('review.bury_hint')} />
            </div>
          </div>
        {/if}
      </article>
    {/if}
  </div>
  <p class="mt-4 text-center text-xs text-muted-foreground">
    {feedback ? $t('review.shortcuts_result') : machineGraded ? (gradedRevealed ? $t('review.shortcuts_give_up') : $t('review.shortcuts_graded')) : revealed ? $t('review.shortcuts') : $t('review.shortcuts_reveal')}{lastUndo ? ` · ${$t('review.shortcuts_undo')}` : ''}
  </p>
</Page>
