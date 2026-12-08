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

/**
 * The exceptions pmdoc's CanonicalInlineSource names, each by its rule:
 * - `commentSpaces`: a comment's line ending in a text group with whitespace on both sides, where
 *   KaTeX draws two spaces and the canonical form one;
 * - `commentControlWords`: a control word before a comment in a text group whose next line starts
 *   with whitespace, where KaTeX draws a space and the canonical form none;
 * - `verbDollars`: a dollar inside a verb gains a visible backslash, so Markdown can hold it;
 * - `splits`: a verb split into several adds only the wrappers of each more verb to the HTML.
 */
export type DrawingException = "commentSpaces" | "commentControlWords" | "verbDollars" | "splits";

/** A token of KaTeX 0.16.47's lexer, or a comment it skips, in UTF-16 units of its source. */
interface KatexToken {
  kind: "space" | "controlSpace" | "verb" | "controlWord" | "symbol" | "comment";
  start: number;
  end: number;
  /** A verb's content, a control word's name, or a symbol's text. */
  text: string;
}

// KaTeX's token pattern (node_modules/katex/src/Lexer.ts, tokenRegexString), sticky so that each
// token starts where the one before it ends; `[\s\S]` is its `[^]`, one UTF-16 unit. The groups
// are whitespace, a control space, a `\verb*` delimiter and content, a `\verb` delimiter and
// content, a control word's name, and any other code point with its accents or a control symbol.
const katexToken =
  /([ \r\n\t]+)|(\\(?:\n|[ \r\t]+\n?)[ \r\t]*)|\\verb\*([\s\S])(.*?)\3|\\verb([^*a-zA-Z])(.*?)\5|(\\[a-zA-Z@]+)[ \r\n\t]*|([!-[\]-\u2027\u202A-\uD7FF\uF900-\uFFFF][\u0300-\u036f]*|[\uD800-\uDBFF][\uDC00-\uDFFF][\u0300-\u036f]*|\\[^\uD800-\uDFFF])/y;

/** The tokens KaTeX reads in `source` and the comments it skips, up to where it refuses one. */
function katexTokens(source: string): KatexToken[] {
  const tokens: KatexToken[] = [];
  for (let start = 0; start < source.length; ) {
    katexToken.lastIndex = start;
    const match = katexToken.exec(source);
    if (match === null) break;
    let end = katexToken.lastIndex;
    let token: KatexToken;
    if (match[8] === "%") {
      // The comment character: KaTeX reads on after the next line feed, or at the source's end.
      const lineFeed = source.indexOf("\n", end);
      end = lineFeed < 0 ? source.length : lineFeed + 1;
      token = { kind: "comment", start, end, text: "" };
    } else if (match[1] !== undefined) token = { kind: "space", start, end, text: match[1] };
    else if (match[2] !== undefined) token = { kind: "controlSpace", start, end, text: match[2] };
    else if (match[3] !== undefined) token = { kind: "verb", start, end, text: match[4] };
    else if (match[5] !== undefined) token = { kind: "verb", start, end, text: match[6] };
    else if (match[7] !== undefined) token = { kind: "controlWord", start, end, text: match[7] };
    else token = { kind: "symbol", start, end, text: match[8] };
    tokens.push(token);
    start = end;
  }
  return tokens;
}

// KaTeX's functions that read their argument in text mode (functions/text.ts, functions/hbox.ts).
const textFunctions: Record<string, true> = {
  "\\text": true,
  "\\textrm": true,
  "\\textsf": true,
  "\\texttt": true,
  "\\textnormal": true,
  "\\textbf": true,
  "\\textmd": true,
  "\\textit": true,
  "\\textup": true,
  "\\emph": true,
  "\\hbox": true,
};

/**
 * `source` as TeX reads each comment of a text group where the first two exceptions apply, each
 * of which it adds to `exceptions`: without the next line's leading whitespace, where whitespace
 * or a control word stands before the comment. KaTeX draws that whitespace as a space, and the
 * canonical form joins it to the whitespace or the control word before, as TeX skips it.
 */
function withTexComments(
  source: string,
  tokens: KatexToken[],
  exceptions: Set<DrawingException>
): string {
  // The open groups, innermost last: whether KaTeX reads each in text mode, and its closing token.
  const groups = [{ text: false, close: "" }];
  let opensText = false;
  let before: KatexToken | undefined;
  let commented = false;
  let read = "";
  let written = 0;
  for (const token of tokens) {
    const group = groups[groups.length - 1];
    if (token.kind === "comment") {
      commented ||= group.text;
      continue;
    }
    if (commented && token.kind === "space") {
      const exception =
        before?.kind === "controlWord"
          ? "commentControlWords"
          : before?.kind === "space" || before?.kind === "controlSpace"
            ? "commentSpaces"
            : undefined;
      if (exception !== undefined) {
        exceptions.add(exception);
        read += source.slice(written, token.start);
        written = token.end;
        continue;
      }
    }
    commented = false;
    before = token;
    if (token.kind === "symbol") {
      if (token.text === group.close && groups.length > 1) groups.pop();
      else if (token.text === "{") groups.push({ text: opensText || group.text, close: "}" });
      else if (group.text && (token.text === "$" || token.text === "\\(")) {
        groups.push({ text: false, close: token.text === "$" ? "$" : "\\)" });
      }
    }
    // A text function's argument may follow whitespace and comments.
    if (token.kind !== "space") {
      opensText = token.kind === "controlWord" && textFunctions[token.text] === true;
    }
  }
  return read + source.slice(written);
}

/** `canonical` with only the dollars that gained a backslash inside a verb taken back. */
function withBareVerbDollars(
  canonical: string,
  canonicalTokens: KatexToken[],
  sourceTokens: KatexToken[]
): string {
  const escaped: boolean[] = [];
  for (const verb of sourceTokens) {
    if (verb.kind !== "verb") continue;
    for (const dollar of verb.text.matchAll(/(\\*)\$/g)) escaped.push(dollar[1].length % 2 === 1);
  }
  let index = 0;
  let bare = "";
  let written = 0;
  for (const verb of canonicalTokens) {
    if (verb.kind !== "verb") continue;
    // A verb's closing delimiter is one unit, right after its content.
    const contentEnd = verb.end - 1;
    bare += canonical.slice(written, contentEnd - verb.text.length);
    bare += verb.text.replace(/(\\*)\$/g, (dollar, run: string) =>
      escaped[index++] === false && run.length % 2 === 1 ? `${run.slice(1)}$` : dollar
    );
    written = contentEnd;
  }
  return index === escaped.length ? bare + canonical.slice(written) : canonical;
}

// Where one verb's HTML ends and the next one's begins: the `mord text` span of a verb closes
// right after its last `texttt` span, and the next one opens before its first.
const verbSeam = /(?<=<\/span>)<\/span><span class="mord text">(?=<span class="mord texttt)/;

/**
 * Two parts of one verb's HTML as KaTeX draws them in one verb: without the seam between them,
 * and with the `texttt` spans on both sides of it as one where they open alike, as KaTeX joins
 * neighbouring code points of one font into one span.
 */
function joinedVerbParts(left: string, right: string): string {
  const open = left.lastIndexOf("<span ");
  const tag = left.slice(open, left.indexOf(">", open) + 1);
  return right.startsWith(tag)
    ? left.slice(0, -"</span>".length) + right.slice(tag.length)
    : left + right;
}

/**
 * Whether `after` draws `before` with `splits` more verbs, each a part of a verb of `before`:
 * joining only the parts of those verbs (joinedVerbParts) gives `before` exactly, so every verb
 * boundary and font span of `before` stays.
 */
function splitsOnly(before: string, after: string, splits: number): boolean {
  const verbs = before.split(verbSeam);
  const parts = after.split(verbSeam);
  if (parts.length !== verbs.length + splits) return false;
  let next = 0;
  for (const [index, verb] of verbs.entries()) {
    let joined = parts[next++];
    // A verb may take every part that no later verb of `before` needs.
    while (joined !== verb && parts.length - next > verbs.length - index - 1) {
      joined = joinedVerbParts(joined, parts[next++]);
    }
    if (joined !== verb) return false;
  }
  return next === parts.length;
}

/**
 * The exceptions that explain how the canonical form's drawing, `after`, differs from the
 * source's, `before`, or null where they do not. Each exception that applies is undone before the
 * drawings are compared, so a drawing that two exceptions explain together is accepted: the first
 * two in the source (withTexComments), the third in the canonical form (withBareVerbDollars), and
 * the fourth in the comparison (splitsOnly). Splits apply inside and outside a table cell.
 */
export function drawingException(
  source: string,
  canonical: string,
  before: string,
  after: string | null,
  draw: (source: string) => string | null
): DrawingException[] | null {
  const exceptions = new Set<DrawingException>();
  const sourceTokens = katexTokens(source);
  const canonicalTokens = katexTokens(canonical);
  const read = withTexComments(source, sourceTokens, exceptions);
  const bare = withBareVerbDollars(canonical, canonicalTokens, sourceTokens);
  if (bare !== canonical) exceptions.add("verbDollars");
  const splits =
    canonicalTokens.filter(({ kind }) => kind === "verb").length -
    sourceTokens.filter(({ kind }) => kind === "verb").length;
  if (splits > 0) exceptions.add("splits");
  if (exceptions.size === 0) return null;
  const expected = read === source ? before : draw(read);
  const drawing = bare === canonical ? after : draw(bare);
  if (expected === null || drawing === null) return null;
  const same = splits > 0 ? splitsOnly(expected, drawing, splits) : drawing === expected;
  return same ? [...exceptions] : null;
}
