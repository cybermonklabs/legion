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
 * - `verbDollars`: a dollar inside a verb that no held `\text{` group of the written form holds
 *   gains a visible backslash, so Markdown can hold it;
 * - `splits`: a verb of the source split into several, whose parts hold its content in order,
 *   adds only the wrappers of each more verb to the HTML;
 * - `controlSpaceLines`: a control space in a text group whose whitespace holds two or more LF
 *   bytes, where KaTeX draws the whitespace from the second LF on as a space and the canonical
 *   form folds it into the control space.
 */
export type DrawingException =
  | "commentSpaces"
  | "commentControlWords"
  | "verbDollars"
  | "splits"
  | "controlSpaceLines";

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

// The arguments KaTeX 0.16.47 reads in text mode, by position, of each function and macro that has
// one: true where the argument opens a text group, false where it opens none (a colour, a size or
// math). The functions are those whose argTypes entry is "text" or "hbox" (functions/text.ts,
// hbox.ts, enclose.ts, raisebox.ts, genfrac.ts and environment.ts); the macros are those of
// macros.ts that put an argument in a text function: \llap, \rlap and \clap wrap it in \textrm,
// and \underbar in \text. \boxed is \fbox{$\displaystyle{#1}$}, so its argument is math inside
// the box's text. \tag puts its argument in \text too, but draws only in display mode. Any other
// function's brace group is read in the mode around it.
const textArguments: Record<string, boolean[]> = {
  "\\text": [true],
  "\\textrm": [true],
  "\\textsf": [true],
  "\\texttt": [true],
  "\\textnormal": [true],
  "\\textbf": [true],
  "\\textmd": [true],
  "\\textit": [true],
  "\\textup": [true],
  "\\emph": [true],
  "\\hbox": [true],
  "\\fbox": [true],
  "\\angl": [true],
  "\\colorbox": [false, true],
  "\\fcolorbox": [false, false, true],
  "\\raisebox": [false, true],
  "\\genfrac": [false, false, false, true, false, false],
  "\\begin": [true],
  "\\end": [true],
  "\\llap": [true],
  "\\rlap": [true],
  "\\clap": [true],
  "\\underbar": [true],
  "\\boxed": [false],
};

/**
 * `source` without each run of whitespace in a text group that KaTeX draws as a space and the
 * canonical form joins to what stands before it, where the first two exceptions or the fifth
 * apply, each of which it adds to `exceptions`. After a comment, that is the next line's leading
 * whitespace, where whitespace or a control word stands before the comment: the canonical form
 * joins it to them, as TeX skips it. Right after a control space, it is the whitespace from a
 * second line ending on: the canonical form folds the whole run into the control space.
 */
function withoutJoinedWhitespace(
  source: string,
  tokens: KatexToken[],
  exceptions: Set<DrawingException>
): string {
  // The open groups, innermost last: whether KaTeX reads each in text mode, its closing token,
  // and the arguments its function still reads once it closes.
  const groups: { text: boolean; close: string; rest: boolean[] }[] = [
    { text: false, close: "", rest: [] },
  ];
  // The arguments the function before still reads (textArguments), each of which may follow
  // whitespace and comments.
  let args: boolean[] = [];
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
    if (token.kind === "space") {
      // A control space takes the spaces, tabs and CRs after its backslash, a line feed after
      // them if one follows, and the spaces, tabs and CRs after that line feed, so whitespace
      // right after it in a text group starts at a second line feed. In a text group with no
      // comment open, `before` is the token right before this one: a comment there would have
      // opened one, a space never follows a space, and a control space is never dropped.
      const exception = commented
        ? before?.kind === "controlWord"
          ? "commentControlWords"
          : before?.kind === "space" || before?.kind === "controlSpace"
            ? "commentSpaces"
            : undefined
        : group.text && before?.kind === "controlSpace"
          ? "controlSpaceLines"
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
    if (token.kind === "space") continue;
    const symbol = token.kind === "symbol" ? token.text : "";
    if (symbol === group.close && groups.length > 1) {
      groups.pop();
      args = group.rest;
    } else if (symbol === "{") {
      groups.push({ text: args[0] ?? group.text, close: "}", rest: args.slice(1) });
      args = [];
    } else if (group.text && (symbol === "$" || symbol === "\\(")) {
      groups.push({ text: false, close: symbol === "$" ? "$" : "\\)", rest: [] });
      args = [];
    } else if (token.kind === "controlWord" && textArguments[token.text] !== undefined) {
      args = textArguments[token.text];
    } else if (args.length > 0) {
      // Any other token is a whole argument.
      args = args.slice(1);
    }
  }
  return read + source.slice(written);
}

/**
 * Where each held `\text{` group of `text` starts and ends, in UTF-16 units, as Pandoc 3.9 reads
 * inline math (`mathInlineWith` and its `inBalancedBraces`, src/Text/Pandoc/Parsing/Math.hs of
 * jgm/pandoc at tag 3.9). Outside a held group a backslash and the code point after it are read as
 * one, so `\text{` opens a group only at a backslash that starts such a pair; the group is held
 * where its braces balance, and is then read whole. Inside it the code point after a backslash
 * counts no brace and, where it is a backslash, escapes the next one too, so a run of backslashes
 * and the code point after it count none. Pandoc knows neither verbs nor comments, so neither hides
 * a brace here. It shares nothing with the editor's own reading (src/math.ts), which it checks.
 */
function heldTextGroups(text: string): [number, number][] {
  const groups: [number, number][] = [];
  for (let at = 0; at < text.length; at++) {
    if (text.charCodeAt(at) !== 92) continue;
    let end = -1;
    if (text.startsWith("text{", at + 1)) {
      let depth = 0;
      let escaped = false;
      for (let unit = at + 5; unit < text.length && end < 0; unit++) {
        const code = text.charCodeAt(unit);
        if (code === 92) escaped = true;
        else if (escaped) escaped = false;
        else if (code === 123) depth++;
        else if (code === 125 && --depth === 0) end = unit + 1;
      }
    }
    if (end < 0) {
      at++;
    } else {
      groups.push([at, end]);
      at = end - 1;
    }
  }
  return groups;
}

/** A verb of a canonical form: from its `\verb` to its closing delimiter, and its content. */
interface CanonicalVerb {
  start: number;
  end: number;
  content: string;
}

interface CanonicalVerbs {
  text: string;
  verbs: CanonicalVerb[];
}

/**
 * `canonical` with only the dollars that gained a backslash inside a verb taken back, and its
 * verbs as they then stand: each dollar of a verb that the source leaves bare and that no held
 * `\text{` group of the written form holds. That form's groups are read on it (heldTextGroups),
 * since it is what is stored and read back: where a verb's new delimiter leaves a bare brace that
 * closes a group the source held, the dollars after that brace stand outside it.
 */
function withBareVerbDollars(canonical: string, sourceVerbs: KatexToken[]): CanonicalVerbs {
  const canonicalTokens = katexTokens(canonical);
  // Whether each dollar of the source's verbs, in order, is bare there.
  const bare: boolean[] = [];
  for (const verb of sourceVerbs) {
    for (const dollar of verb.text.matchAll(/(\\*)\$/g)) bare.push(dollar[1].length % 2 === 0);
  }
  const held = heldTextGroups(canonical);
  let group = 0;
  let index = 0;
  let text = "";
  let written = 0;
  const verbs: CanonicalVerb[] = [];
  for (const verb of canonicalTokens) {
    if (verb.kind !== "verb") continue;
    // A verb's closing delimiter is one unit, right after its content.
    const contentEnd = verb.end - 1;
    const contentStart = contentEnd - verb.text.length;
    const start = text.length + verb.start - written;
    text += canonical.slice(written, contentStart);
    const content = verb.text.replace(/(\\*)\$/g, (dollar, run: string, offset: number) => {
      const at = contentStart + offset + run.length;
      while (group < held.length && held[group][1] <= at) group++;
      const inGroup = group < held.length && held[group][0] <= at;
      const undone = bare[index++] === true && !inGroup && run.length % 2 === 1;
      return undone ? `${run.slice(1)}$` : dollar;
    });
    text += content;
    verbs.push({ start, end: text.length + 1, content });
    written = contentEnd;
  }
  if (index === bare.length) return { text: text + canonical.slice(written), verbs };
  return {
    text: canonical,
    verbs: canonicalTokens
      .filter(({ kind }) => kind === "verb")
      .map((verb) => ({ start: verb.start, end: verb.end, content: verb.text })),
  };
}

/**
 * `bare` with each run of its verbs that splits a verb of the source written as that verb again,
 * or undefined where its verbs, in order, are not one run for each verb of the source: a run's
 * parts stand next to each other, none of them is empty, and together they hold that verb's
 * content.
 */
function withJoinedVerbs(
  source: string,
  sourceVerbs: KatexToken[],
  bare: CanonicalVerbs
): string | undefined {
  let joined = "";
  let written = 0;
  let next = 0;
  for (const verb of sourceVerbs) {
    const first = next;
    let at = 0;
    do {
      const part = bare.verbs[next];
      if (part === undefined || (next > first && part.start !== bare.verbs[next - 1].end)) {
        return undefined;
      }
      if ((part.content === "" && verb.text !== "") || !verb.text.startsWith(part.content, at)) {
        return undefined;
      }
      at += part.content.length;
      next++;
    } while (at < verb.text.length);
    if (next - first > 1) {
      joined += bare.text.slice(written, bare.verbs[first].start);
      joined += source.slice(verb.start, verb.end);
      written = bare.verbs[next - 1].end;
    }
  }
  return next === bare.verbs.length ? joined + bare.text.slice(written) : undefined;
}

// Where one verb's HTML ends and the next one's begins: the `mord text` span of a verb closes
// right after its last `texttt` span, and the next one opens before its first. `\texttt` draws the
// same spans, so withJoinedVerbs first holds each split to a verb of the source.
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
 * two and the fifth in the source (withoutJoinedWhitespace), the third in the canonical form
 * (withBareVerbDollars), and the fourth in the comparison, where the canonical form with each
 * split joined again draws as the source (withJoinedVerbs) and the split drawing adds only verb
 * seams (splitsOnly). Splits apply inside and outside a table cell.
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
  const read = withoutJoinedWhitespace(source, sourceTokens, exceptions);
  const sourceVerbs = sourceTokens.filter(({ kind }) => kind === "verb");
  const bare = withBareVerbDollars(canonical, sourceVerbs);
  if (bare.text !== canonical) exceptions.add("verbDollars");
  const splits = bare.verbs.length - sourceVerbs.length;
  if (splits > 0) exceptions.add("splits");
  if (exceptions.size === 0) return null;
  const expected = read === source ? before : draw(read);
  if (expected === null) return null;
  if (splits > 0) {
    const joined = withJoinedVerbs(source, sourceVerbs, bare);
    if (joined === undefined || (joined !== read && draw(joined) !== expected)) return null;
  }
  const drawing = bare.text === canonical ? after : draw(bare.text);
  if (drawing === null) return null;
  const same = splits > 0 ? splitsOnly(expected, drawing, splits) : drawing === expected;
  return same ? [...exceptions] : null;
}
