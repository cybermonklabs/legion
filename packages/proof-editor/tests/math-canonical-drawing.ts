import { renderFormula } from "../src/math-katex";

/** The editor's KaTeX drawing without the source annotation, or null for an error. */
export function drawn(target: HTMLElement, source: string): string | null {
  try {
    renderFormula(source, target, false);
  } catch {
    return null;
  }
  for (const annotation of Array.from(target.querySelectorAll("annotation"))) annotation.remove();
  return target.innerHTML;
}

// The first two exceptions: KaTeX keeps whitespace at a comment's line ending in a text group.
// The third: a dollar inside a verb gains a visible backslash so Markdown can hold it.
export const drawingExceptions = ["\\text{a %c\n b}", "\\text{\\LaTeX%c\n b}", "\\verb|$|"];

// Closed verb tokens precede ordinary backslash pairs and comments, as in KaTeX's lexer.
const verbTokens =
  /\\verb\*([\s\S])([^\n\r\u2028\u2029]*?)\1|\\verb([^*a-zA-Z])([^\n\r\u2028\u2029]*?)\3|\\[\s\S]|%[^\n]*(?:\n|$)/g;

/** Takes back only dollars that gained a backslash inside a verb, keeping source escapes. */
function withBareVerbDollars(canonical: string, source: string): string {
  const escaped: boolean[] = [];
  for (const match of source.matchAll(verbTokens)) {
    const content = match[2] ?? match[4];
    if (content === undefined) continue;
    for (const dollar of content.matchAll(/(\\*)\$/g)) escaped.push(dollar[1].length % 2 === 1);
  }
  let index = 0;
  const undone = canonical.replace(verbTokens, (verb, starDelimiter, starBody, delimiter, body) => {
    const content: string | undefined = starBody ?? body;
    if (content === undefined) return verb;
    const bare = content.replace(/(\\*)\$/g, (dollar, run: string) => {
      const wasEscaped = escaped[index++];
      return wasEscaped === false && run.length % 2 === 1 ? `${run.slice(1)}$` : dollar;
    });
    const opener = starDelimiter === undefined ? `\\verb${delimiter}` : `\\verb*${starDelimiter}`;
    return opener + bare + (starDelimiter ?? delimiter);
  });
  return index === escaped.length ? undone : canonical;
}

// The fourth and last exception: splitting a verb adds only a texttt seam to its HTML.
const textttSeam = '</span></span><span class="mord text"><span class="mord texttt">';

/** Whether the only drawing change is one more texttt span per verb added by a split. */
function moreTextttSpans(source: string, canonical: string, before: string, after: string) {
  const count = (text: string) =>
    Array.from(text.matchAll(verbTokens)).filter(
      (match) => match[2] !== undefined || match[4] !== undefined
    ).length;
  const splits = count(canonical) - count(source);
  const mathml = (drawing: string) => drawing.slice(0, drawing.indexOf('<span class="katex-html"'));
  return (
    splits > 0 &&
    mathml(after) === mathml(before) &&
    after.split(textttSeam).length === before.split(textttSeam).length + splits &&
    after.replaceAll(textttSeam, "") === before.replaceAll(textttSeam, "")
  );
}

/**
 * Classifies a drawing difference under the named whitespace/dollar exceptions, the verb-dollar
 * rule, or a verb split. Splits apply inside and outside a table cell.
 */
export function drawingException(
  source: string,
  canonical: string,
  before: string,
  after: string | null,
  draw: (source: string) => string | null
): "named" | "verbDollars" | "split" | null {
  if (after !== null && drawingExceptions.includes(source)) return "named";
  const bare = withBareVerbDollars(canonical, source);
  const undone = bare === canonical ? after : draw(bare);
  if (undone !== after && undone === before) return "verbDollars";
  if (undone !== null && moreTextttSpans(source, canonical, before, undone)) return "split";
  return null;
}
