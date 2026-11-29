/**
 * Which faces carry math.
 *
 * engram typesets exactly the delimiters the reference Anki release typesets: inline `\(…\)` and display `\[…\]`. The
 * Markdown `$…$` and `$$…$$` forms are deliberately not supported. A dollar is also a currency, a shell variable and a code
 * character, and a delimiter cannot tell those apart: measured on the vendored MathJax, enabling `$` turned
 * `价格 $10，折扣后 $20` and `路径 $HOME 和 $PATH` into formulas and their words disappeared, while a rule set that rejects
 * those cases still leaves legitimate formulas unrecognised. Content that needs typesetting is therefore written in the
 * delimiters the reference release accepts, which also keeps a note rendering the same after its package travels to Anki.
 *
 * The frame asks `hasMathDelimiters` after writing a face into its document, because MathJax is a 1.3 MB script that should
 * only be requested for a face that has math. The parent asks `htmlMayHaveMath` on the server-rendered HTML it already holds,
 * to decide whether to warm that script up before the face arrives.
 */

/** Element subtrees MathJax itself never typesets; the scan skips them so a script's own text cannot request the load. */
const SKIP_TAGS = new Set(['SCRIPT', 'STYLE', 'TEXTAREA', 'MJX-CONTAINER']);

const SHOW_TEXT = 4;
const FILTER_ACCEPT = 1;
const FILTER_REJECT = 2;

/** textNodes collects the text runs under `root`, skipping the subtrees MathJax does not typeset. */
function textNodes(root: Node): Text[] {
  const owner = root.nodeType === 9 ? (root as Document) : ((root as Element).ownerDocument as Document | null);
  if (!owner) return [];
  const walker = owner.createTreeWalker(root, SHOW_TEXT, {
    acceptNode(node: Node): number {
      for (let element = (node as Text).parentElement; element; element = element.parentElement) {
        if (SKIP_TAGS.has(element.tagName)) return FILTER_REJECT;
      }
      return FILTER_ACCEPT;
    },
  });
  const nodes: Text[] = [];
  for (let node = walker.nextNode(); node; node = walker.nextNode()) nodes.push(node as Text);
  return nodes;
}

/** hasMathDelimiters reports whether `root` holds a delimiter MathJax would process. */
export function hasMathDelimiters(root: Node): boolean {
  for (const node of textNodes(root)) {
    const value = node.nodeValue ?? '';
    if (value.includes('\\(') || value.includes('\\[')) return true;
  }
  return false;
}

/**
 * htmlMayHaveMath is the cheap string gate for the parent page, which knows a face's HTML before it renders: a true result
 * only decides whether to warm MathJax up in advance, so it checks the delimiters and nothing else.
 */
export function htmlMayHaveMath(html: string | undefined | null): boolean {
  if (!html) return false;
  return html.includes('\\(') || html.includes('\\[');
}
