import { describe, it, expect } from 'vitest';
import { MATHJAX_CONFIG } from '../lib/mathjax';

/**
 * The SPA typesetting configuration keeps the delimiter set the reference Anki release typesets.
 *
 * The same script runs in the card frame with Anki's reviewer configuration, so a delimiter accepted here and rejected there —
 * or the other way round — would render one note two ways. `$$…$$` used to be enabled only on this side; it is not a
 * delimiter engram supports, and a note carrying it stays literal text in both documents.
 */
describe('SPA MathJax delimiters', () => {
  it('accepts exactly the Anki inline and display delimiters', () => {
    expect(MATHJAX_CONFIG.tex.inlineMath).toEqual([['\\(', '\\)']]);
    expect(MATHJAX_CONFIG.tex.displayMath).toEqual([['\\[', '\\]']]);
  });

  it('does not enable a dollar delimiter', () => {
    const delimiters = [...MATHJAX_CONFIG.tex.inlineMath, ...MATHJAX_CONFIG.tex.displayMath].flat();
    expect(delimiters.some((delimiter) => delimiter.includes('$'))).toBe(false);
  });
});
