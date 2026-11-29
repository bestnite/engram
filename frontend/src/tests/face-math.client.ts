import { describe, it, expect } from 'vitest';
import { hasMathDelimiters, htmlMayHaveMath } from '../lib/mathjax/face-math';

/**
 * The delimiter set engram typesets.
 *
 * It is the set the reference Anki release typesets: inline `\(…\)` and display `\[…\]`. The Markdown dollar forms are not
 * supported on purpose — a dollar is also a price, a shell variable and a code character, and enabling the delimiter was
 * measured to turn `价格 $10，折扣后 $20` and `路径 $HOME 和 $PATH` into formulas. These cases lock that decision in both the
 * direction that matters: an Anki face asks for MathJax, and a face full of dollars does not.
 */
describe('hasMathDelimiters', () => {
  function build(html: string): HTMLElement {
    const root = document.createElement('div');
    root.innerHTML = html;
    return root;
  }

  it('reports an inline pair', () => {
    expect(hasMathDelimiters(build('设 \\(x\\) 为未知数'))).toBe(true);
  });

  it('reports a display pair', () => {
    expect(hasMathDelimiters(build('<p>\\[a+b\\]</p>'))).toBe(true);
  });

  it('reports a dollar pair as text, not math', () => {
    expect(hasMathDelimiters(build('设 $x$ 为未知数，块级 $$a+b$$'))).toBe(false);
  });

  it('reports a price as text', () => {
    expect(hasMathDelimiters(build('价格 $10，折扣后 $20。'))).toBe(false);
  });

  it('ignores delimiters inside a script, a style, a textarea or an already typeset formula', () => {
    expect(hasMathDelimiters(build('<script>var a = "\\\\(x\\\\)";</script>'))).toBe(false);
    expect(hasMathDelimiters(build('<style>/* \\[x\\] */</style>'))).toBe(false);
    expect(hasMathDelimiters(build('<textarea>\\[x\\]</textarea>'))).toBe(false);
    expect(hasMathDelimiters(build('<mjx-container>\\[x\\]</mjx-container>'))).toBe(false);
  });

  it('reports a face without math', () => {
    expect(hasMathDelimiters(build('没有公式的正文'))).toBe(false);
  });
});

describe('htmlMayHaveMath', () => {
  it('accepts the two Anki delimiters', () => {
    expect(htmlMayHaveMath('行内 \\(x\\)')).toBe(true);
    expect(htmlMayHaveMath('块级 \\[x\\]')).toBe(true);
  });

  it('rejects the dollar forms and an empty face', () => {
    expect(htmlMayHaveMath('设 $x$ 为未知数')).toBe(false);
    expect(htmlMayHaveMath('块级 $$x$$')).toBe(false);
    expect(htmlMayHaveMath('')).toBe(false);
    expect(htmlMayHaveMath(null)).toBe(false);
  });
});
