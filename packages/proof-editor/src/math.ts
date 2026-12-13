import { Fragment, type Mark, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { AddMarkStep } from "@milkdown/kit/prose/transform";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { $nodeSchema, $prose } from "@milkdown/kit/utils";
import type { Literal, Root } from "mdast";
import type { Extension as FromMarkdownExtension } from "mdast-util-from-markdown";
import { mathFromMarkdown } from "mdast-util-math";
import { defaultHandlers, type Handle, type State as WriterState } from "mdast-util-to-markdown";
import { math } from "micromark-extension-math";
import type {
  Code,
  Construct,
  Effects,
  State,
  TokenizeContext,
  Tokenizer,
} from "micromark-util-types";
import remarkGfm from "remark-gfm";
import remarkParse from "remark-parse";
import { type Processor, type Transformer, unified } from "unified";
import { guardAttentionWriting, protectLeadingMathText } from "./attention-readback";
import { type BlockSchema, creatable } from "./block-schema";
import { withBlockIdSpec } from "./editor/schema/block-ids";
import { flankFusedRuns } from "./fused-delimiter-runs";

interface MathLiteral extends Literal {
  type: "math_inline" | "math_block";
}

declare module "mdast" {
  interface PhrasingContentMap {
    math_inline: MathLiteral;
    dispatchMathBrace: Literal & { type: "dispatchMathBrace" };
    dispatchNumericReference: Literal & { type: "dispatchNumericReference" };
  }
  interface RootContentMap {
    math_block: MathLiteral;
    dispatchMathBrace: Literal & { type: "dispatchMathBrace" };
    dispatchNumericReference: Literal & { type: "dispatchNumericReference" };
  }
}

declare module "micromark-util-types" {
  interface TokenTypeMap {
    dispatchMathInline: "dispatchMathInline";
    dispatchMathBlock: "dispatchMathBlock";
    dispatchMathLine: "dispatchMathLine";
  }
}

// The White_Space characters, which the dollar rules refuse right after an opening `$` and right
// before a closing one, as Go's (unicode.IsSpace) do. Each is one UTF-16 unit.
const whiteSpace = /\p{White_Space}/u;
const whitespace = (code: Code): boolean =>
  code !== null && (code < 0 || whiteSpace.test(String.fromCodePoint(code)));
const ending = (code: Code): boolean => code === null || code === -3 || code === -4 || code === -5;
// A character KaTeX reads into a control word.
const controlWordLetter = /[A-Za-z@]/;

/**
 * Keeps source byte for byte when Markdown reads it back from its own dollar spelling, in a cell
 * where `cell` says. Every rewrite below reaches only a source that does not read back that way.
 * Follows pmdoc's CanonicalInlineSource and its shared testdata/math-canonical-source.json rows.
 * The live editor keeps a source as typed. Markdown's balanced `\text{…}` groups hold their
 * dollars, even where a brace inside a verb ends one before KaTeX's group ends. Dollars pair at
 * their KaTeX brace depth, ignoring verb regions: a pair wholly inside one held group stays bare,
 * and every other pair is written `\(` and `\)`, including a pair across that held boundary.
 * KaTeX's functions/math.ts reads `$` and `\(` as the same text-mode math body, each with its own
 * closing token, so the pair still draws alike and Markdown finds no closing dollar there.
 *
 * KaTeX draws a source and its canonical form alike but for the five exceptions listed above
 * CanonicalInlineSource, which
 * tests/math-canonical-drawing.ts recognises by rule: in a text-mode argument, a space or a control
 * word before a comment whose next line starts with whitespace can lose a space; a dollar in a verb
 * outside a held group gains a visible backslash; a split verb keeps the same MathML and visible
 * text with one more `texttt` span per split, except only in a table cell where a macro or accent
 * takes as its argument a verb whose content holds a backslash immediately before a pipe:
 * splitting that verb may change the drawing, but both source and canonical form must draw without
 * an error; and in a text-mode argument, a control space whose whitespace holds two or more LF
 * bytes loses a space, since KaTeX draws the whitespace from the second LF on as a space of its own.
 *
 * Every pass keeps the character of the token KaTeX's `\char` macro takes after its backtick and
 * any comments (charTokens). Before any other pass, such a token that the passes would read as a
 * `\verb` (verbOpener), a closed verb or the control word `\verb` with the whitespace after it
 * where its delimiter closes nothing on its line, is written `v`, the character `\char` reads from
 * it (charVerbsAsV): `\char`\verb!a\|b!` is `\char`v`, and the delimiter of an unclosed one and
 * the rest of its line stay source of their own. That pass reads the source as written, its
 * comments as KaTeX skips them, since dropping a comment joins its line to the next. In a cell an
 * escaped `|` there is written as the `|` alone, where `\Vert` would draw `V`. Where the end trim
 * would take that character, the backtick and the token are written as its decimal number, which
 * the macro reads as the same character: `\char`\ ` is `\char32`.
 */
export function canonicalInlineSource(source: string, cell = false): string {
  let [canonical, closed] = canonicalInlinePass(source, cell);
  // A closure consumes its line's first unclosed verb and all later verbs. The line then has
  // no open delimiter to reserve. Other lines retain a free delimiter as a witness for each
  // opener. Rereading the new closed content only changes dollar/comment handling, which adds
  // no listed or fallback unit, so the second run cannot close another verb.
  if (closed) [canonical] = canonicalInlinePass(canonical, cell);
  if (canonical !== source && readsBackAsItself(source, cell)) return source;
  return canonical;
}

/**
 * One inline source between dollars in a paragraph, or in a one-column table cell where `cell`
 * says, with each `|` written `\|` there (escapeCellPipes), which the cell's reader takes off
 * again: pmdoc's inlineFormulaMarkdown, and the spelling readsBackAsItself reads.
 */
export function inlineFormulaMarkdown(source: string, cell: boolean): string {
  const markdown = `Before $${cell ? escapeCellPipes(source) : source}$ after.\n`;
  return cell ? `| h |\n| --- |\n| ${markdown.slice(0, -1)} |\n` : markdown;
}

let inlineSourceReader: Processor<Root, Root, Root> | undefined;
let attentionWritingReader: Processor<Root, Root, Root> | undefined;

/** The attention guard's separate lazy reader, using this module's creating grammar. */
function parseAttentionWriting(source: string): Root {
  attentionWritingReader ??= unified().use(remarkParse).use(remarkGfm).use(remarkMath).freeze();
  return attentionWritingReader.parse(source);
}

/**
 * Reads only a fixed paragraph or cell with the same micromark dollar extension and GFM table
 * reader as the headless editor, with math enabled as on a creating build. Other document plugins
 * cannot affect this context. Parsing uses no writer; the registered to-Markdown handlers are not
 * called. Keeping this reader here avoids the headless editor's import cycle through math schemas.
 */
export function readsBackAsItself(source: string, cell: boolean): boolean {
  if (/[\r\n]/.test(source)) return false;
  const markdown = inlineFormulaMarkdown(source, cell);
  inlineSourceReader ??= unified()
    .use(remarkParse)
    .use(remarkGfm)
    .use(remarkMath, { enabled: true })
    .freeze();
  const reader = inlineSourceReader;
  let count = 0;
  let same = false;
  function walk(node: { type: string; value?: string; children?: unknown[] }): void {
    if (node.type === "math_inline") {
      count++;
      same = node.value === source;
    }
    for (const child of node.children ?? []) {
      if (count > 1 || (count === 1 && !same)) return;
      walk(child as typeof node);
    }
  }
  walk(reader.parse(markdown));
  return count === 1 && same;
}

/** One run of the canonical passes, and whether it closed a verb no delimiter could keep open. */
function canonicalInlinePass(source: string, cell: boolean): [string, boolean] {
  let line = trimInlineSource(withoutComments(charVerbsAsV(source)));
  // The one line can close a `\verb` a line ending cut, at its end: trim that line too.
  if (/[\n\r]/.test(line)) line = trimInlineSource(oneLineSource(line));
  const [respelled, closed] = respelledVerbs(line, cell);
  line = escapedDollars(trimInlineSource(respelled));
  return [settledOpenVerbs(cell && line.includes("|") ? cellVerts(line) : line), closed];
}

/**
 * `source` with each token a `\char` takes (charTokens) that the passes would read as a `\verb`
 * (verbOpener) written `v`, the character `\char` reads from that token: a closed verb token, or the
 * control word `\verb`, with the whitespace after it, whose delimiter closes nothing on its line.
 * It reads `source` with its comments, as KaTeX's lexer does.
 */
function charVerbsAsV(source: string): string {
  if (!source.includes("\\verb") || !source.includes("\\char")) return source;
  let written = "";
  let from = 0;
  for (const token of charTokens(source, closedVerbs(source))) {
    if (verbOpener(source, token.start) === undefined) continue;
    // A verb that a code point above U+FFFF closes ends after that code point's second unit, as
    // pmdoc's verb token does.
    const end = (source.codePointAt(token.end - 1) as number) > 0xffff ? token.end + 1 : token.end;
    written += `${source.slice(from, token.start)}v`;
    from = end;
  }
  return from === 0 ? source : written + source.slice(from);
}

/** Writes unescapedDollars' replacements; an empty replacement keeps a held dollar bare. */
function escapedDollars(source: string): string {
  let written = "";
  let from = 0;
  for (const { at, replacement } of unescapedDollars(source)) {
    if (replacement === "") continue;
    written += `${source.slice(from, at)}\\${replacement}`;
    from = at + 1;
  }
  return from === 0 ? source : written + source.slice(from);
}

/**
 * `source` with each `|` that ends an odd run of backslashes written, with that last backslash,
 * `\Vert`, and a space after it where a letter or `@` follows; a `\|` that `\char` takes as its
 * character (charTokens) is written as the `|` alone.
 */
function cellVerts(source: string): string {
  // The verbs are read only for a source that may hold a `\char`.
  const chars = source.includes("\\char") ? charTokens(source, closedVerbs(source)) : [];
  let taken = 0;
  let verts = "";
  let written = 0;
  let backslashes = 0;
  for (let index = 0; index < source.length; index++) {
    const char = source.charAt(index);
    if (char === "|" && backslashes % 2 === 1) {
      while (taken < chars.length && chars[taken].end <= index) taken++;
      verts += source.slice(written, index - 1);
      if (taken < chars.length && chars[taken].start === index - 1) {
        verts += "|";
      } else {
        verts += controlWordLetter.test(source.charAt(index + 1)) ? "\\Vert " : "\\Vert";
      }
      written = index + 1;
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return written === 0 ? source : verts + source.slice(written);
}

/**
 * Folds each LF or CR, with the whitespace around it outside verb regions, into one space, and
 * writes each verb whose delimiter is a line feed or a carriage return, which one line cannot hold,
 * with `freeVerbDelimiter` of its content: a verb's whitespace delimiter before a line ending
 * stays. It reads the regions once, so the line it writes holds no LF or CR. No delimiter it takes
 * is that of a `\verb` earlier on the line it writes that no delimiter closes on its own line of
 * the source, which the taken one would close on the next read (`respelledVerbs` reads a `\verb`
 * that only the join makes on the joined line); a U+2028 or U+2029 that line keeps ends a line
 * there, as `respelledVerbs` reads it.
 */
function oneLineSource(source: string): string {
  const verbs: VerbToken[] = [];
  eachVerb(source, (verb) => {
    verbs.push(verb);
  });
  // Delimiters of earlier open verbs; a pending terminator opener still awaits its next
  // terminator on the written line.
  let open = new VerbTaken();
  let pending = "";
  let pendingAt = 0;
  let line = "";
  let written = 0;
  let next = 0;
  for (let index = 0; index < source.length; ) {
    const verb = verbs[next];
    if (verb?.start === index) {
      next++;
      if (verb.end < 0) {
        open.add(verb.delimiter.charCodeAt(0));
        if (verb.delimiter === "\u2028" || verb.delimiter === "\u2029") {
          pending = verb.delimiter;
          pendingAt = verb.at;
        }
      } else {
        if (verb.delimiter === "\n" || verb.delimiter === "\r") {
          const content = verbContent(source, verb);
          line += source.slice(written, verb.start);
          if (verbWritable(content, open)) {
            line += writeVerb(
              source.slice(verb.start, verb.at),
              verb.delimiter,
              content,
              false,
              open
            );
          } else {
            // No split can avoid the taken set. Defer to the whole-line respelling pass
            // using a terminator that cannot close the pending terminator opener.
            const terminator = pending === "\u2028" ? "\u2029" : "\u2028";
            line += `${source.slice(verb.start, verb.at)}${terminator}${content}${terminator}`;
            pending = "";
          }
          written = verb.end;
        } else if (verb.delimiter === "\u2028" || verb.delimiter === "\u2029") {
          open = new VerbTaken();
          pending = "";
        }
        index = verb.end;
        continue;
      }
    }
    if (!whiteSpace.test(source.charAt(index))) {
      index++;
      continue;
    }
    let end = index;
    let breaks = false;
    let ends = false;
    let after = false;
    while (end < source.length && whiteSpace.test(source.charAt(end))) {
      const space = source.charAt(end);
      breaks ||= space === "\n" || space === "\r";
      const terminator = space === "\u2028" || space === "\u2029";
      ends ||= terminator;
      after ||= terminator && end > pendingAt;
      end++;
    }
    if (breaks) {
      line += `${source.slice(written, index)} `;
      written = end;
      if (index <= pendingAt && pendingAt < end) pending = "";
    } else if (ends) {
      open = new VerbTaken();
      if (after) pending = "";
    }
    index = end;
  }
  return line + source.slice(written);
}

/** How many backslashes run right before `text[at]`. */
function backslashesBefore(text: string, at: number): number {
  let run = 0;
  while (text.charCodeAt(at - 1 - run) === 92) run++;
  return run;
}

/**
 * Drops each comment outside verb regions, which ends at a line feed as KaTeX reads it, with that
 * line feed and any CR inside it, and preserves control-word boundaries.
 */
function withoutComments(source: string): string {
  if (!source.includes("%")) return source;
  const regions = verbRegions(source);
  let kept = "";
  let written = 0;
  let verbEnd = 0;
  let word = false;
  // Whether an odd run of backslashes, which holds no unit of a verb region, ends right before
  // `index`: a verb's closing backslash escapes no `%` after it.
  let escaped = false;
  for (let index = 0; index < source.length; index++) {
    verbEnd = regions?.get(index) ?? verbEnd;
    const char = source.charAt(index);
    if (index >= verbEnd && char === "%" && !escaped) {
      const lineFeed = source.indexOf("\n", index);
      if (lineFeed < 0) break;
      const next = lineFeed + 1;
      kept += source.slice(written, index);
      if (word && controlWordLetter.test(source.charAt(next))) {
        kept += " ";
        word = false;
      }
      written = next;
      index = next - 1;
      continue;
    }
    // Keep the output's lexer state as it is written, including across dropped comments.
    if (index < verbEnd) {
      word = false;
      escaped = false;
    } else if (char === "\\") {
      word = false;
      escaped = !escaped;
    } else {
      word = controlWordLetter.test(char) && (word || escaped);
      escaped = false;
    }
  }
  return written === 0 ? source : kept + source.slice(written);
}

/**
 * A `\verb` KaTeX reads, or would read if a delimiter closed it, in UTF-16 units: `start` is its
 * backslash, `at` its delimiter, of `openingWidth` units, and `end` its exclusive end, or -1
 * where no delimiter closes it before `lineEnd`, the line terminator, or the source's end, that
 * ends its content. `width` is the one unit KaTeX reads as the closing delimiter, and
 * `codePointEnd` the exclusive end of the code point that unit begins, as pmdoc's `end` is, or -1.
 */
interface VerbToken {
  start: number;
  at: number;
  width: number;
  openingWidth: number;
  end: number;
  codePointEnd: number;
  lineEnd: number;
  delimiter: string;
}

/**
 * What follows the token's delimiter, up to its closing delimiter, or to the end of that line where
 * none closes it.
 */
function verbContent(source: string, verb: VerbToken): string {
  return source.slice(
    verb.at + verb.openingWidth,
    verb.end < 0 ? verb.lineEnd : verb.end - verb.width
  );
}

// The units the `.` of KaTeX's verb patterns does not match.
const verbLineTerminator = /[\n\r\u2028\u2029]/;
// A combining diacritical mark, which KaTeX's lexer reads into the token before it.
const combiningMark = /[\u0300-\u036f]/;

/** The offset of the first line terminator at or after `from`, or the source's length. */
function lineTerminatorFrom(source: string, from: number): number {
  let at = from;
  while (at < source.length && !verbLineTerminator.test(source.charAt(at))) at++;
  return at;
}

/**
 * Calls `visit` with each `\verb` of `source` where KaTeX 0.16.47's lexer reads one, in order. Its
 * token pattern (node_modules/katex/src/Lexer.ts, tokenRegexString) reads `\verb\*([^]).*?\4` and
 * `\verb([^*a-zA-Z]).*?\5` at the start of a token: a delimiter of one UTF-16 unit, a line
 * terminator among them, then units that hold none, through the next unit that is the delimiter.
 * A token starts at a backslash that ends an odd run, which holds no unit of a verb token, and not
 * after a `%` that a combining mark does not follow, which comments out its line through the next
 * line feed.
 */
function eachVerb(source: string, visit: (verb: VerbToken) => void): void {
  scanVerbs(source, false, visit);
}

/**
 * Reads eachVerb's tokens. When respelling, an unclosed verb's delimiter is already treated as
 * its replacement: it escapes nothing and starts no comment in the written form.
 */
function scanVerbs(source: string, respelling: boolean, visit: (verb: VerbToken) => void): void {
  if (!source.includes("\\verb")) return;
  // The line that holds a token's content, and the last offset in it of each unit, read once it is
  // needed.
  const line: { start: number; end: number; last?: Map<string, number> } = {
    start: 0,
    end: lineTerminatorFrom(source, 0),
  };
  let escaped = false;
  for (let index = 0; index < source.length; index++) {
    const char = source.charAt(index);
    if (!escaped && char === "%" && !combiningMark.test(source.charAt(index + 1))) {
      const next = source.indexOf("\n", index + 1);
      if (next < 0) return;
      index = next;
      continue;
    }
    const opener = !escaped && char === "\\" ? verbOpener(source, index) : undefined;
    if (opener !== undefined) {
      const from = opener.at + opener.width;
      while (from > line.end) {
        line.start = line.end + 1;
        line.end = lineTerminatorFrom(source, line.start);
        line.last = undefined;
      }
      const openingWidth = /[\ud800-\udbff]/.test(opener.delimiter) ? 2 : opener.width;
      const verb = {
        start: index,
        ...opener,
        openingWidth,
        end: -1,
        codePointEnd: -1,
        lineEnd: line.end,
      };
      if (verbLineTerminator.test(opener.delimiter)) {
        if (source.charAt(line.end) === opener.delimiter) verb.end = line.end + 1;
      } else {
        if (line.last === undefined) {
          line.last = new Map();
          for (let at = line.start; at < line.end; at++) line.last.set(source.charAt(at), at);
        }
        // Failed candidates never search the rest of the line; successful searches cover
        // disjoint tokens, so all delimiter searches are linear.
        if ((line.last.get(opener.delimiter) ?? -1) >= from) {
          verb.end = source.indexOf(opener.delimiter, from) + opener.width;
        }
      }
      if (verb.end >= 0) {
        const close = verb.end - verb.width;
        verb.codePointEnd = close + ((source.codePointAt(close) as number) > 0xffff ? 2 : 1);
      }
      visit(verb);
      if (verb.end >= 0) {
        index = verb.end - 1;
        continue;
      }
      if (respelling) {
        index = opener.at + opener.width - 1;
        escaped = false;
        continue;
      }
    }
    escaped = char === "\\" && !escaped;
  }
}

/** Each verb token's start and exclusive end, measured in UTF-16 units. */
function verbRegions(source: string): Map<number, number> | undefined {
  if (!source.includes("\\verb")) return undefined;
  const regions = new Map<number, number>();
  eachVerb(source, (verb) => {
    if (verb.end >= 0) regions.set(verb.start, verb.end);
  });
  return regions;
}

/** The verb tokens of `source` that a delimiter closes, in order. */
function closedVerbs(source: string): VerbToken[] {
  const verbs: VerbToken[] = [];
  eachVerb(source, (verb) => {
    if (verb.end >= 0) verbs.push(verb);
  });
  return verbs;
}

// The list of canonical verb delimiters, in preference order.
const verbDelimiters = "|!+/:;=";

const verbListed = (unit: number) => verbDelimiters.indexOf(String.fromCharCode(unit));
const verbFallbackFirst = 0xa1;
const verbFallbackLast = 0xffff;

/** A fallback is one non-whitespace, non-surrogate UTF-16 unit in the bounded range. */
function verbFallback(unit: number): boolean {
  return (
    unit >= verbFallbackFirst &&
    unit <= verbFallbackLast &&
    (unit < 0xd800 || unit > 0xdfff) &&
    !whiteSpace.test(String.fromCharCode(unit))
  );
}

function nextVerbFallback(unit: number): number {
  for (
    unit = Math.max(unit, verbFallbackFirst);
    unit <= verbFallbackLast && !verbFallback(unit);
    unit++
  ) {
    if (unit >= 0xd800 && unit <= 0xdfff) unit = 0xdfff;
  }
  return unit;
}

let fallbackCount: number | undefined;
function verbFallbackCount(): number {
  if (fallbackCount === undefined) {
    fallbackCount = 0;
    for (
      let unit = nextVerbFallback(0);
      unit <= verbFallbackLast;
      unit = nextVerbFallback(unit + 1)
    ) {
      fallbackCount++;
    }
  }
  return fallbackCount;
}

/** Delimiters of earlier unclosed verbs, with successor links past runs of taken fallbacks. */
class VerbTaken {
  fallbacks = new Map<number, number>();
  constructor(public listed = 0) {}

  has(unit: number): boolean {
    const index = verbListed(unit);
    return index >= 0 ? (this.listed & (1 << index)) !== 0 : this.fallbacks.has(unit);
  }

  add(unit: number): void {
    const index = verbListed(unit);
    if (index >= 0) this.listed |= 1 << index;
    else if (verbFallback(unit)) this.fallbacks.set(unit, nextVerbFallback(unit + 1));
  }

  free(unit: number): number {
    unit = nextVerbFallback(unit);
    let root = unit;
    for (let next = this.fallbacks.get(root); next !== undefined; next = this.fallbacks.get(root)) {
      root = next;
    }
    while (unit !== root) {
      const next = this.fallbacks.get(unit) as number;
      this.fallbacks.set(unit, root);
      unit = next;
    }
    return root;
  }
}

/**
 * The first fallback at or after `from` that neither `held` nor `taken` holds, as pmdoc's
 * freeVerbFallback. Each step after the first stands on a fallback that `held` holds.
 */
function freeVerbFallback(from: number, held: Set<number>, taken: VerbTaken): number | undefined {
  for (let unit = taken.free(from); unit <= verbFallbackLast; unit = taken.free(unit + 1)) {
    if (!held.has(unit)) return unit;
  }
  return undefined;
}

interface VerbHeld {
  has(unit: number): boolean;
  fallback(taken: VerbTaken): number | undefined;
}

/** The first listed delimiter keepsVerbDelimiter allows, or else the first fallback free of both. */
function freeVerbDelimiter(held: VerbHeld, taken: VerbTaken, bar: boolean): number | undefined {
  for (let at = 0; at < verbDelimiters.length; at++) {
    const delimiter = verbDelimiters.charCodeAt(at);
    if (keepsVerbDelimiter(delimiter, held.has(delimiter), bar, taken)) return delimiter;
  }
  return held.fallback(taken);
}

/**
 * The one rule for a listed delimiter, as pmdoc's: a verb takes `delimiter`, or keeps it as its
 * own, only where it is listed, `|` only where `bar`, its content does not hold it (`held` is
 * whether it does), and no earlier unclosed verb of its line has it (`taken`).
 */
function keepsVerbDelimiter(
  delimiter: number,
  held: boolean,
  bar: boolean,
  taken: VerbTaken
): boolean {
  return verbListed(delimiter) >= 0 && (bar || delimiter !== 124) && !held && !taken.has(delimiter);
}

/** Whether a closed verb holding `content` keeps its own delimiter, `own`. */
function keepsOwnVerb(own: number, content: string, cell: boolean, taken: VerbTaken): boolean {
  return keepsVerbDelimiter(
    own,
    verbListed(own) >= 0 && content.includes(String.fromCharCode(own)),
    verbBar(content, cell),
    taken
  );
}

/**
 * Whether a verb holding `content` may take `|`: out of a cell, or where the content ends in no
 * odd run of backslashes, so that a cell never reads that backslash and the `|` as `\Vert`.
 */
function verbBar(content: string, cell: boolean): boolean {
  return !cell || backslashesBefore(content, content.length) % 2 === 0;
}

/** Closed content builds its held fallback set only when a fallback is needed. */
class VerbText implements VerbHeld {
  private fallbacks: Set<number> | undefined;
  constructor(private text: string) {}

  has(unit: number): boolean {
    return this.text.includes(String.fromCharCode(unit));
  }

  fallback(taken: VerbTaken): number | undefined {
    if (this.fallbacks === undefined) {
      this.fallbacks = new Set();
      for (let at = 0; at < this.text.length; at++) {
        const unit = this.text.charCodeAt(at);
        if (verbFallback(unit)) this.fallbacks.add(unit);
      }
    }
    return freeVerbFallback(verbFallbackFirst, this.fallbacks, taken);
  }
}

/** A backwards-read suffix only gains units, so its fallback search never restarts. */
class VerbSuffix implements VerbHeld {
  private units = new Set<number>();
  private low = verbFallbackFirst;

  add(text: string): void {
    for (let at = 0; at < text.length; at++) this.addUnit(text.charCodeAt(at));
  }

  addUnit(unit: number): void {
    if (verbFallback(unit) || verbListed(unit) >= 0) this.units.add(unit);
  }

  has(unit: number): boolean {
    return this.units.has(unit);
  }

  fallback(taken: VerbTaken): number | undefined {
    this.low = nextVerbFallback(this.low);
    while (this.low <= verbFallbackLast && this.units.has(this.low)) {
      this.low = nextVerbFallback(this.low + 1);
    }
    return freeVerbFallback(this.low, this.units, taken);
  }
}

function verbFree(unit: number, cell: boolean, taken: VerbTaken): boolean {
  return (
    (verbFallback(unit) || (verbListed(unit) >= 0 && !(cell && unit === 124))) && !taken.has(unit)
  );
}

function verbFreeCount(cell: boolean, taken: VerbTaken): number {
  let count = verbFallbackCount() - taken.fallbacks.size;
  for (let at = 0; at < verbDelimiters.length; at++) {
    if (verbFree(verbDelimiters.charCodeAt(at), cell, taken)) count++;
  }
  return count;
}

/** Longest prefixes each missing a free delimiter; split before the code point completing the set. */
function verbPieces(content: string, cell: boolean, taken: VerbTaken): string[] {
  const free = verbFreeCount(cell, taken);
  const pieces: string[] = [];
  let held = new Set<number>();
  let start = 0;
  for (let at = 0; at < content.length; at++) {
    const unit = content.charCodeAt(at);
    if (held.has(unit) || !verbFree(unit, cell, taken)) continue;
    if (held.size + 1 === free) {
      pieces.push(content.slice(start, at));
      start = at;
      held = new Set();
    }
    held.add(unit);
  }
  pieces.push(content.slice(start));
  return pieces;
}

/** Writes a closed verb or repeated exhaustion splits, as pmdoc's writeVerb does. */
function writeVerb(
  opener: string,
  own: string,
  content: string,
  cell: boolean,
  taken: VerbTaken
): string {
  let delimiter = own.charCodeAt(0);
  if (!keepsOwnVerb(delimiter, content, cell, taken)) {
    const free = freeVerbDelimiter(new VerbText(content), taken, verbBar(content, cell));
    if (free === undefined) {
      // Callers reserve only listed units, or check verbWritable before writing.
      return verbPieces(content, cell, taken)
        .map((part) => writeVerb(opener, own, part, cell, taken))
        .join("");
    }
    delimiter = free;
  }
  const char = String.fromCharCode(delimiter);
  return `${opener}${char}${content}${char}`;
}

/** A free delimiter or two free units suffice to write the closed content without taken units. */
function verbWritable(content: string, taken: VerbTaken): boolean {
  return (
    freeVerbDelimiter(new VerbText(content), taken, true) !== undefined ||
    verbFreeCount(false, taken) >= 2
  );
}

/** Cell splits precede delimiter-exhaustion splits. */
function verbSpelling(
  opener: string,
  own: string,
  content: string,
  cell: boolean,
  taken: VerbTaken
): string {
  let text = "";
  for (let first = true; content !== "" || first; first = false) {
    const split = cell ? oddBarIn(content) : -1;
    const cut = split < 0 ? content.length : split;
    text += writeVerb(opener, own, content.slice(0, cut), cell, taken);
    content = content.slice(cut);
  }
  return text;
}

interface VerbRewrite {
  start: number;
  end: number;
  text: string;
}

/** Disjoint edits arrive from right to left. */
function applyVerbRewrites(source: string, from: number, to: number, edits: VerbRewrite[]): string {
  let text = "";
  for (let index = edits.length - 1; index >= 0; index--) {
    const edit = edits[index];
    text += source.slice(from, edit.start) + edit.text;
    from = edit.end;
  }
  return text + source.slice(from, to);
}

/**
 * A verb token of respelledVerbs with its plan, as pmdoc's plannedVerb: `taken`, the listed
 * delimiters that earlier unclosed verbs of its written line take; `listed`, the one it takes while
 * it stays unclosed, or 0 where it takes a fallback if one is free; `writtenEnd`, its written
 * line's end; and `firstOpen`, the index of that line's first unclosed verb up to it, or -1.
 */
interface PlannedVerb extends VerbToken {
  taken: number;
  listed: number;
  writtenEnd: number;
  firstOpen: number;
}

/**
 * Plans listed open delimiters forwards, then chooses fallbacks backwards from the written suffix.
 * Closed fallbacks do not reserve provisional open fallbacks: those openers avoid their final units.
 */
function respelledVerbs(source: string, cell: boolean): [string, boolean] {
  const verbs: PlannedVerb[] = [];
  const removed = new Set<number>();
  scanVerbs(source, true, (verb) => {
    verbs.push({ ...verb, taken: 0, listed: 0, writtenEnd: 0, firstOpen: -1 });
    if (verbLineTerminator.test(verb.delimiter)) {
      removed.add(verb.at);
      if (verb.end >= 0) removed.add(verb.end - verb.width);
    }
  });
  if (verbs.length === 0) return [source, false];
  const endings: number[] = [];
  for (let at = 0; at < source.length; at++) {
    if (verbLineTerminator.test(source.charAt(at)) && !removed.has(at)) endings.push(at);
  }
  endings.push(source.length);
  const last: number[] = [];
  let taken = new VerbTaken();
  let line = 0;
  let firstOpen = -1;
  let indexed = false;
  for (let index = 0; index < verbs.length; index++) {
    const verb = verbs[index];
    while (endings[line] < verb.start) {
      line++;
      taken = new VerbTaken();
      firstOpen = -1;
      indexed = false;
    }
    verb.taken = taken.listed;
    verb.writtenEnd = endings[line];
    if (verb.end < 0) {
      if (firstOpen < 0) firstOpen = index;
      if (!indexed) {
        const text = source.slice(verb.start, endings[line]);
        for (let at = 0; at < verbDelimiters.length; at++) {
          last[at] = verb.start + text.lastIndexOf(verbDelimiters.charAt(at));
        }
        indexed = true;
      }
      const from = verb.at + verb.openingWidth;
      const own = verb.delimiter.charCodeAt(0);
      const at = verbListed(own);
      if (keepsVerbDelimiter(own, at >= 0 && last[at] >= from, true, taken)) verb.listed = own;
      else {
        for (let at = 0; at < verbDelimiters.length; at++) {
          const candidate = verbDelimiters.charCodeAt(at);
          if (keepsVerbDelimiter(candidate, last[at] >= from, true, taken)) {
            verb.listed = candidate;
            break;
          }
        }
      }
      taken.add(verb.listed);
    }
    verb.firstOpen = firstOpen;
  }
  const edits: VerbRewrite[] = [];
  let held = new VerbSuffix();
  let scanned = 0;
  let end = -1;
  let lineEdits = 0;
  let closed = false;
  for (let index = verbs.length - 1; index >= 0; index--) {
    const verb = verbs[index];
    if (verb.writtenEnd !== end) {
      end = verb.writtenEnd;
      scanned = end;
      lineEdits = edits.length;
      held = new VerbSuffix();
    }
    const reserved = new VerbTaken(verb.taken);
    const opener = source.slice(verb.start, verb.at);
    if (verb.end >= 0) {
      held.add(source.slice(verb.codePointEnd, scanned));
      const content = verbContent(source, verb);
      let text = source.slice(verb.start, verb.codePointEnd);
      if (
        (cell && oddBarIn(content) >= 0) ||
        !keepsOwnVerb(verb.delimiter.charCodeAt(0), content, cell, reserved)
      ) {
        text = verbSpelling(opener, verb.delimiter, content, cell, reserved);
      }
      if (text !== source.slice(verb.start, verb.codePointEnd))
        edits.push({ start: verb.start, end: verb.codePointEnd, text });
      held.add(text);
      scanned = verb.start;
      continue;
    }
    const from = verb.at + verb.openingWidth;
    held.add(source.slice(from, scanned));
    const delimiter = verb.listed || freeVerbDelimiter(held, reserved, true);
    if (delimiter !== undefined) {
      edits.push({ start: verb.at, end: from, text: String.fromCharCode(delimiter) });
      held.addUnit(delimiter);
      scanned = verb.at;
      continue;
    }
    // No delimiter can leave this line open: its one rewrite replaces the edits made for it so
    // far, and the loop goes on before the line's first unclosed verb.
    const rewrite = closeLine(
      source,
      verbs.slice(verb.firstOpen, index + 1),
      end,
      edits.slice(lineEdits),
      cell
    );
    edits.length = lineEdits;
    edits.push(rewrite);
    held = new VerbSuffix();
    held.add(rewrite.text);
    scanned = rewrite.start;
    index = verb.firstOpen;
    closed = true;
  }
  return [applyVerbRewrites(source, 0, source.length, edits), closed];
}

/**
 * What closeLine writes in place of the delimiter of an unclosed verb that a line terminator
 * delimits, which the closed verb's content then holds, since that content can hold no line
 * terminator. KaTeX reads `|` there as itself, the comment, dollar and brace rules read nothing in
 * it, and it follows the `b` or `*` of its `\verb` or `\verb*`, so it ends no odd run of
 * backslashes that a cell would write as `\Vert`.
 */
const lineClosedDelimiter = "|";

/**
 * The one rewrite of a written line on which the unclosed verb `verbs[verbs.length - 1]` has no
 * free delimiter, as pmdoc's closeLine: the line's first unclosed verb, `verbs[0]`, closed at the
 * line's end, `end`, and split as needed. `edits` are the rewrites already made for the line's
 * verbs after `verbs`, from right to left, and the returned rewrite replaces them. The closed
 * verb's content is the rest of the line as `edits` leave it, with each verb of `verbs` after the
 * first that a line terminator delimits respelled, so that the content holds no line terminator.
 */
function closeLine(
  source: string,
  verbs: PlannedVerb[],
  end: number,
  edits: VerbRewrite[],
  cell: boolean
): VerbRewrite {
  for (let index = verbs.length - 1; index > 0; index--) {
    const verb = verbs[index];
    if (!verbLineTerminator.test(verb.delimiter)) continue;
    if (verb.end >= 0) {
      const opener = source.slice(verb.start, verb.at);
      const text = verbSpelling(
        opener,
        verb.delimiter,
        verbContent(source, verb),
        cell,
        new VerbTaken()
      );
      edits.push({ start: verb.start, end: verb.codePointEnd, text });
    } else {
      edits.push({ start: verb.at, end: verb.at + verb.openingWidth, text: lineClosedDelimiter });
    }
  }
  const first = verbs[0];
  const content = applyVerbRewrites(source, first.at + first.openingWidth, end, edits);
  const opener = source.slice(first.start, first.at);
  return {
    start: first.start,
    end,
    text: verbSpelling(opener, first.delimiter, content, cell, new VerbTaken()),
  };
}

/** The first bar after an odd run of backslashes, or -1. */
function oddBarIn(content: string): number {
  let run = 0;
  for (let index = 0; index < content.length; index++) {
    const char = content.charAt(index);
    if (char === "|" && run % 2 === 1) return index;
    run = char === "\\" ? run + 1 : 0;
  }
  return -1;
}

/**
 * Settles open fallbacks after dollar and cell spelling, reading each final suffix once.
 * A free delimiter always remains: the preceding passes remove candidate units, never add them.
 * Later verbs keep their fallback or switch to a bar freed by the cell rewrite.
 */
function settledOpenVerbs(source: string): string {
  const verbs: (VerbToken & { taken: number })[] = [];
  let taken = 0;
  let lineEnd = -1;
  let fallback = false;
  eachVerb(source, (verb) => {
    if (verb.end >= 0) return;
    if (verb.lineEnd !== lineEnd) {
      taken = 0;
      lineEnd = verb.lineEnd;
    }
    verbs.push({ ...verb, taken });
    const index = verbListed(verb.delimiter.charCodeAt(0));
    if (index >= 0) taken |= 1 << index;
    else fallback = true;
  });
  if (!fallback) return source;
  let held = new VerbSuffix();
  let scanned = source.length;
  let end = -1;
  let changed = false;
  for (let index = verbs.length - 1; index >= 0; index--) {
    const verb = verbs[index];
    if (verb.lineEnd !== end) {
      held = new VerbSuffix();
      end = verb.lineEnd;
      scanned = end;
    }
    held.add(source.slice(verb.at + verb.openingWidth, scanned));
    if (verbListed(verb.delimiter.charCodeAt(0)) < 0) {
      const delimiter = freeVerbDelimiter(held, new VerbTaken(verb.taken), true);
      if (delimiter !== undefined) {
        const char = String.fromCharCode(delimiter);
        changed ||= char !== verb.delimiter;
        verb.delimiter = char;
      }
    }
    held.addUnit(verb.delimiter.charCodeAt(0));
    scanned = verb.at;
  }
  if (!changed) return source;
  let result = "";
  let written = 0;
  for (const verb of verbs) {
    result += source.slice(written, verb.at) + verb.delimiter;
    written = verb.at + verb.openingWidth;
  }
  return result + source.slice(written);
}

interface VerbOpener {
  at: number;
  delimiter: string;
  width: number;
}

/**
 * The delimiter of the `\verb` or `\verb*` at `index` of `source`, where KaTeX may read a verb
 * token with it: where it stands and the one UTF-16 unit it is.
 */
function verbOpener(source: string, index: number): VerbOpener | undefined {
  if (!source.startsWith("\\verb", index)) return undefined;
  let at = index + "\\verb".length;
  const star = source.charAt(at) === "*";
  if (star) at++;
  if (at >= source.length) return undefined;
  const delimiter = source.charAt(at);
  return star || !/[*A-Za-z]/.test(delimiter) ? { at, delimiter, width: 1 } : undefined;
}

/**
 * Balanced `\text{…}` groups as Pandoc reads them, in UTF-16 units. Verb tokens do not affect
 * this count: backslash runs and their following character alone escape braces.
 */
function heldTextGroups(source: string): Map<number, number> | undefined {
  if (!source.includes("\\text{")) return undefined;
  const groups = new Map<number, number>();
  const pending: number[] = [];
  textGroupBraces(source, false, (index, code) => {
    if (code === 123) {
      pending.push(index);
    } else if (pending.length > 0) {
      const open = pending.pop() as number;
      if (opensTextGroup(source, open)) groups.set(open - 5, index + 1);
    }
  });
  return groups;
}

/** The braces heldTextGroups counts: a backslash run and its following code point count nothing. */
function textGroupBraces(
  source: string,
  escaped: boolean,
  brace: (at: number, code: number) => void
): boolean {
  for (let index = 0; index < source.length; ) {
    const code = source.codePointAt(index) as number;
    if (code === 92) escaped = true;
    else if (escaped) escaped = false;
    else if (code === 123 || code === 125) brace(index, code);
    index += code > 0xffff ? 2 : 1;
  }
  return escaped;
}

function opensTextGroup(source: string, at: number): boolean {
  return at >= 5 && source.slice(at - 5, at) === "\\text";
}

interface InlineDollar {
  at: number;
  replacement: string;
  /** The held group's exclusive end, zero outside one. */
  held: number;
}

/**
 * Locates unescaped dollars and the replacement each needs: empty keeps one in its held group,
 * `$` escapes one outside, and `(` and `)` write a pair not wholly inside one held group. Pairing
 * follows KaTeX's braces across held-group boundaries, while heldTextGroups decides which dollars
 * Markdown holds, in verb content too. Verb regions hide their braces and dollars from pairing,
 * but only a held group keeps their dollars bare. The one scan visits held groups' content rather
 * than skipping them, so it can pair a dollar inside one with a partner beyond it.
 * The token `\char` takes after its backtick (charTokens) is data: no `\char` starts
 * inside it, a brace in it opens or closes no group, and a dollar in it pairs with nothing. A run
 * of backslashes counts every unit here, a verb region's too, as Markdown's dollar rule reads it: a
 * `$` it reads as escaped needs no backslash, and one it reads bare outside a held group gets one.
 */
function unescapedDollars(source: string): InlineDollar[] {
  const dollars: InlineDollar[] = [];
  if (!source.includes("$")) return dollars;
  const held = heldTextGroups(source);
  // The verb regions in order, each read once, by the loop where it starts, and the tokens
  // `\char` takes, each left behind once the loop passes its end.
  const verbs = closedVerbs(source);
  const chars = charTokens(source, verbs);
  const pending = [-1];
  let backslashes = 0;
  let verbEnd = 0;
  let heldEnd = 0;
  let next = 0;
  let taken = 0;
  for (let index = 0; index < source.length; index++) {
    if (verbs[next]?.start === index) verbEnd = Math.max(verbEnd, verbs[next++].end);
    const char = source.charAt(index);
    if (index >= heldEnd) {
      heldEnd = char === "\\" && backslashes % 2 === 0 ? (held?.get(index) ?? 0) : 0;
    }
    while (taken < chars.length && chars[taken].end <= index) taken++;
    const consumed = taken < chars.length && chars[taken].start <= index;
    if (index < verbEnd) {
      if (char === "$" && backslashes % 2 === 0 && heldEnd === 0) {
        dollars.push({ at: index, replacement: "$", held: 0 });
      }
    } else if (backslashes % 2 === 0) {
      if (char === "$") {
        dollars.push({ at: index, replacement: heldEnd === 0 ? "$" : "", held: heldEnd });
        const depth = pending.length - 1;
        const open = pending[depth];
        if (consumed) {
          // `\char` takes this dollar as its character: it pairs with nothing.
        } else if (open >= 0) {
          if (heldEnd === 0 || dollars[open].held !== heldEnd) {
            dollars[open].replacement = "(";
            dollars[dollars.length - 1].replacement = ")";
          }
          pending[depth] = -1;
        } else {
          pending[depth] = dollars.length - 1;
        }
      } else if (consumed) {
        // A brace `\char` takes as its character opens or closes no group.
      } else if (char === "{") {
        pending.push(-1);
      } else if (char === "}" && pending.length > 1) {
        pending.pop();
      }
    }
    backslashes = char === "\\" ? backslashes + 1 : 0;
  }
  return dollars;
}

/**
 * The token a `\char` takes as its character: `backtick` is the offset of that `\char`'s backtick
 * (charTokenAt), `start` the token's first unit, after any comments KaTeX's lexer skips, and `end`
 * the token's exclusive end (charTokenEnd).
 */
interface CharToken {
  backtick: number;
  start: number;
  end: number;
}

/**
 * The token each `\char` of `source` takes as its character, in order; `verbs` are the source's
 * closed verb tokens, in order (closedVerbs). A `\char` is read at a backslash that no odd run of
 * backslashes escapes, as KaTeX's lexer reads it (withoutComments), outside verb regions, comments
 * and the token an earlier `\char` takes. A comment is a `%` that a line feed follows, through
 * that line feed, as withoutComments drops it; a source the comment pass has read holds none.
 * Every pass that must keep such a token reads it here. The one scan is linear, and a source that
 * holds no `\char` is not scanned.
 */
function charTokens(source: string, verbs: VerbToken[]): CharToken[] {
  const tokens: CharToken[] = [];
  if (!source.includes("\\char")) return tokens;
  const lastFeed = source.lastIndexOf("\n");
  let verbEnd = 0;
  let charEnd = 0;
  // Whether an odd run of backslashes, which holds no unit of a verb region, ends right before
  // `index`.
  let escaped = false;
  let next = 0;
  for (let index = 0; index < source.length; index++) {
    while (next < verbs.length && verbs[next].start <= index) {
      verbEnd = Math.max(verbEnd, verbs[next++].end);
    }
    const outside = index >= verbEnd && index >= charEnd && !escaped;
    const end = outside ? afterComments(source, index, lastFeed) : index;
    if (end > index) {
      // A comment holds no `\char`, and its line feed escapes nothing.
      index = end - 1;
      continue;
    }
    const backslash = source.charCodeAt(index) === 92;
    if (backslash && outside) {
      const at = charTokenAt(source, index, lastFeed);
      if (at > 0) {
        const start = afterComments(source, at, lastFeed);
        charEnd = charTokenEnd(source, start, verbs[next]);
        tokens.push({ backtick: at - 1, start, end: charEnd });
      }
    }
    escaped = backslash && index >= verbEnd && !escaped;
  }
  return tokens;
}

/**
 * The offset past the comments that start at `at`, each a `%` that a line feed follows, through
 * that line feed, as withoutComments drops one, or `at` where none starts there: KaTeX's lexer
 * skips them between any two tokens. `lastFeed` is the offset of the source's last line feed, or
 * -1, so a `%` after it, which no line feed follows, costs no search.
 */
function afterComments(source: string, at: number, lastFeed: number): number {
  while (at < lastFeed && source.charAt(at) === "%") at = source.indexOf("\n", at) + 1;
  return at;
}

/**
 * The offset just past the backtick of a `\char` that KaTeX reads at index, an unescaped backslash
 * outside verb regions and comments, or zero: the control word `\char`, then any spaces, tabs,
 * LFs and CRs, which KaTeX's lexer reads into the control word, then any comments (afterComments,
 * `lastFeed` as there), which the lexer skips, then a backtick. Whitespace after a comment is a
 * token of its own, which `\char` would take in place of a backtick. KaTeX's `\char` macro
 * (src/macros.ts) takes the token after that backtick, and after any comments there, as its
 * character, unexpanded (charTokenEnd).
 */
function charTokenAt(source: string, index: number, lastFeed: number): number {
  if (!source.startsWith("\\char", index)) return 0;
  let at = index + "\\char".length;
  if (controlWordLetter.test(source.charAt(at))) return 0;
  while (at < source.length && " \t\n\r".includes(source.charAt(at))) at++;
  at = afterComments(source, at, lastFeed);
  return source.charAt(at) === "`" ? at + 1 : 0;
}

/**
 * The offset just past the token KaTeX's `\char` macro takes as its character at `at`, where that
 * token starts (charTokens); `verb` is the first closed verb token of `source` after that `\char`.
 * The macro pops the one token KaTeX's lexer (src/Lexer.ts, tokenRegexString) reads there,
 * unexpanded: a run of spaces, tabs, LFs and CRs; a control space; a verb token; a control word
 * with the spaces, tabs, LFs and CRs after it; a control symbol, a backslash then one unit that is
 * no surrogate; or one code point, a surrogate pair being one, with the combining marks (U+0300 to
 * U+036F) after it. That token is data: none of its units is a command, a brace or a math shift. No
 * comment starts at `at`, so a `%` there, which no line feed follows, is one code point. At the
 * source's end the token is empty, and a backslash before the end or before a surrogate, which
 * KaTeX refuses, is a token of its own.
 */
function charTokenEnd(source: string, at: number, verb: VerbToken | undefined): number {
  if (at === source.length) return at;
  if (verb?.start === at) return verb.end;
  let end = at + 1;
  const over = (set: string) => {
    while (end < source.length && set.includes(source.charAt(end))) end++;
  };
  const char = source.charAt(at);
  if (" \t\n\r".includes(char)) {
    over(" \t\n\r");
  } else if (char !== "\\") {
    if ((source.codePointAt(at) as number) > 0xffff) end++;
    while (combiningMark.test(source.charAt(end))) end++;
  } else if (end === source.length) {
    // A backslash at the end, which KaTeX refuses.
  } else if (" \t\n\r".includes(source.charAt(end))) {
    // A control space: spaces, tabs and CRs, at most one LF, then spaces, tabs and CRs.
    over(" \t\r");
    if (source.charAt(end) === "\n") end++;
    over(" \t\r");
  } else if (controlWordLetter.test(source.charAt(end))) {
    while (controlWordLetter.test(source.charAt(end))) end++;
    over(" \t\n\r");
  } else if (!/[\ud800-\udfff]/.test(source.charAt(end))) {
    end++;
  }
  return end;
}

/**
 * The decimal number of the character KaTeX's `\char` macro reads from `token`, the last token a
 * `\char` of `source` takes, where a trim that keeps `source` up to `end` would take that
 * character with it: the token's first unit, or the one after its backslash, and 32 for a run of
 * whitespace and for a control space, whose token texts are a space and a backslash then a space
 * (src/Lexer.ts). Undefined where the trim leaves the character, and where the token is a
 * backslash alone, which has none.
 */
function takenCharNumber(source: string, token: CharToken, end: number): string | undefined {
  const at = source.charAt(token.start) === "\\" ? token.start + 1 : token.start;
  if (end > at || at >= token.end) return undefined;
  return String(" \t\n\r".includes(source.charAt(at)) ? 32 : source.charCodeAt(at));
}

/**
 * `source` without edge whitespace and an ending backslash that escapes nothing, until neither,
 * with an ending control space written `\space`: `x \` is `x`, and `x\ ` is `x\space`. The last
 * verb region keeps all its units, none of which is part of the ending run of backslashes. Where
 * that would take the character of the token the last `\char` takes, the `\char`'s backtick and
 * that token are written as the character's number instead (takenCharNumber): `\char` ` and
 * `\char`\ ` are `\char32`.
 */
function trimInlineSource(source: string): string {
  let start = 0;
  while (start < source.length && whiteSpace.test(source.charAt(start))) start++;
  const kept = source.slice(start);
  const verbs = closedVerbs(kept);
  // The verbs are in order and apart, so the last one ends last.
  const verbEnd = verbs[verbs.length - 1]?.end ?? 0;
  const chars = charTokens(kept, verbs);
  const taken: CharToken | undefined = chars[chars.length - 1];
  let rest = kept.length;
  for (;;) {
    let end = rest;
    while (end > verbEnd && whiteSpace.test(kept.charAt(end - 1))) end--;
    let run = 0;
    while (end - run > verbEnd && kept.charCodeAt(end - run - 1) === 92) run++;
    const space = run % 2 === 1 && end < rest && " \t\n\r".includes(kept.charAt(end));
    if (run % 2 === 1 && !space) {
      rest = end - 1;
      continue;
    }
    if (taken !== undefined) {
      const number = takenCharNumber(kept, taken, end);
      if (number !== undefined) return kept.slice(0, taken.backtick) + number;
    }
    return space ? `${kept.slice(0, end)}space` : kept.slice(0, end);
  }
}

/**
 * A table cell's canonical inline source (`canonicalInlineSource(source, true)`) with each `|`
 * written `\|`, as GFM writes one in code; the cell's reader takes that one backslash off again.
 * The escape is whole: the canonical form has already written each `|` that ends an odd run of
 * backslashes as `\Vert`, so every `|` left follows an even run, or none, and takes exactly one
 * backslash, and no other character needs one.
 */
function escapeCellPipes(canonical: string): string {
  let escaped = "";
  for (const char of canonical) escaped += char === "|" ? "\\|" : char;
  return escaped;
}

/** Whether `node` is an inline formula whose canonical source is empty, which no writer writes. */
export function emptyInlineFormula(node: ProseMirrorNode): boolean {
  return (
    node.type.name === "math_inline" && trimInlineSource(withoutComments(node.textContent)) === ""
  );
}

export function mathCreatable(schema: BlockSchema | undefined): boolean {
  return (
    schema !== undefined &&
    ["math_inline", "math_block"].every((name) => {
      const node = schema.nodes?.find((node) => node.name === name);
      return node !== undefined && creatable(schema.version, node);
    })
  );
}

/**
 * Omits erased inline formulas, and those whose canonical source is empty, from a Markdown write
 * without changing the live source editor.
 */
export function withoutEmptyInlineMath(doc: ProseMirrorNode): ProseMirrorNode {
  if (doc.isLeaf) return doc;
  return mapChildren(doc, (child) =>
    emptyInlineFormula(child) ? null : withoutEmptyInlineMath(child)
  );
}

/**
 * Writes each soft break of a textblock holding a formula whose canonical source holds `\text{`
 * as the space it draws as, matching pmdoc's written tree without changing the live document.
 * Both boundary scans start from those same spaces; either writer can spell one as a soft line
 * ending where the later unescapable brace needs a line slot (writeMathBoundaries).
 */
export function withTextGroupSoftBreaksAsSpaces(doc: ProseMirrorNode): ProseMirrorNode {
  if (doc.isLeaf || (doc.isTextblock && !holdsTextGroupFormula(doc))) return doc;
  return mapChildren(doc, (child) =>
    !doc.isTextblock
      ? withTextGroupSoftBreaksAsSpaces(child)
      : child.type.name === "hardbreak" && child.attrs.isInline === true
        ? doc.type.schema.text(" ")
        : child
  );
}

/** The marks Milkdown's serializer writes as an mdast node around their text, out of which its
 *  moveSpaces moves edge whitespace. */
const EDGE_TRIMMED_MARKS: ReadonlySet<string> = new Set([
  "strong",
  "emphasis",
  "strike_through",
  "link",
]);

/** Each stand-in of the write `serializeKeepingMarkEdgeSpaces` runs, with the character it
 *  stands for; undefined outside such a write. */
let edgeSpaceStandIns: ReadonlyMap<string, string> | undefined;

/**
 * Serializes `doc` with `serialize`, keeping, in a document holding a formula, the whitespace at
 * each edge of text under a strong, emphasis, strike or link mark inside that mark. Milkdown's
 * serializer moves such an edge run out of the mark where the run holds an ASCII space at the
 * text's edge, as far as `trimStart` or `trimEnd` trims it. A strong over a space would then be
 * written as no strong at all, a tree other than the one pmdoc writes. Each character of such a
 * run goes through the serializer as a private-use stand-in the document does not hold, and
 * `withMathBoundaries` writes it back before any of its passes reads the tree.
 */
export function serializeKeepingMarkEdgeSpaces(
  doc: ProseMirrorNode,
  serialize: (doc: ProseMirrorNode) => string
): string {
  if (!holdsFormulaNode(doc)) return serialize(doc);
  const held = new Set(doc.textContent);
  const standIns = new Map<string, string>();
  let next = 0xe000;
  const standInOf = (character: string): string => {
    let standIn = standIns.get(character);
    if (standIn === undefined) {
      while (held.has(String.fromCodePoint(next))) next++;
      standIn = String.fromCodePoint(next++);
      standIns.set(character, standIn);
    }
    return standIn;
  };
  const kept = withEdgeSpacesStoodIn(doc, standInOf);
  if (kept === doc) return serialize(doc);
  edgeSpaceStandIns = new Map([...standIns].map(([character, standIn]) => [standIn, character]));
  try {
    return serialize(kept);
  } finally {
    edgeSpaceStandIns = undefined;
  }
}

function holdsFormulaNode(doc: ProseMirrorNode): boolean {
  let found = false;
  doc.descendants((node) => {
    if (node.type.name === "math_inline" || node.type.name === "math_block") found = true;
    return !found;
  });
  return found;
}

/** `node` with the edge runs `serializeKeepingMarkEdgeSpaces` keeps written as stand-ins. A text
 *  under inline code is left alone: Milkdown writes it as a leaf, whose spaces it never moves. */
function withEdgeSpacesStoodIn(
  node: ProseMirrorNode,
  standInOf: (character: string) => string
): ProseMirrorNode {
  if (node.isText) {
    const text = node.text ?? "";
    if (
      !node.marks.some((mark) => EDGE_TRIMMED_MARKS.has(mark.type.name)) ||
      node.marks.some((mark) => mark.type.name === "inlineCode")
    )
      return node;
    let lead = text.startsWith(" ") ? text.length - text.trimStart().length : 0;
    const trail = text.endsWith(" ") ? text.length - text.trimEnd().length : 0;
    if (lead === 0 && trail === 0) return node;
    if (lead + trail > text.length) lead = text.length - trail;
    const standIn = (run: string) => Array.from(run, standInOf).join("");
    const kept =
      standIn(text.slice(0, lead)) +
      text.slice(lead, text.length - trail) +
      standIn(text.slice(text.length - trail));
    return node.type.schema.text(kept, node.marks);
  }
  if (node.isLeaf) return node;
  return mapChildren(node, (child) => withEdgeSpacesStoodIn(child, standInOf));
}

/** Writes back each stand-in of `standIns` in the text values of `node`'s tree. */
function restoreEdgeSpaces(node: MathWriteNode, standIns: ReadonlyMap<string, string>): void {
  if (node.type === "text" && node.value !== undefined) {
    node.value = Array.from(node.value, (character) => standIns.get(character) ?? character).join(
      ""
    );
  }
  for (const child of node.children ?? []) restoreEdgeSpaces(child, standIns);
}

/**
 * `parent` with each child replaced by what `replace` gives for it, and left out where that is
 * null. Where every child comes back the same node, `parent` itself comes back, so a document a
 * write leaves alone keeps its identity.
 */
function mapChildren(
  parent: ProseMirrorNode,
  replace: (child: ProseMirrorNode) => ProseMirrorNode | null
): ProseMirrorNode {
  let children: ProseMirrorNode[] | undefined;
  for (let index = 0; index < parent.childCount; index++) {
    const child = parent.child(index);
    const next = replace(child);
    if (next === child) {
      children?.push(child);
      continue;
    }
    if (children === undefined) {
      children = [];
      for (let earlier = 0; earlier < index; earlier++) children.push(parent.child(earlier));
    }
    if (next !== null) children.push(next);
  }
  return children === undefined ? parent : parent.copy(Fragment.fromArray(children));
}

/** Whether `textblock` holds a formula whose canonical source holds `\text{`. */
function holdsTextGroupFormula(textblock: ProseMirrorNode): boolean {
  for (let index = 0; index < textblock.childCount; index++) {
    const child = textblock.child(index);
    if (
      child.type.name === "math_inline" &&
      canonicalInlineSource(child.textContent).includes("\\text{")
    )
      return true;
  }
  return false;
}

interface MathWriteNode {
  type: string;
  value?: string;
  children?: MathWriteNode[];
  url?: string;
  title?: string | null;
  alt?: string | null;
  identifier?: string;
  label?: string | null;
  depth?: number;
}

interface BoundaryOpen {
  formula?: MathWriteNode;
  at: number;
  held: boolean;
  first: number;
  last: number;
}

/** A string of a link or an image node that its writer writes through `safe`. */
type SafePart = "alt" | "url" | "title";

interface BoundaryBrace {
  node: MathWriteNode;
  /** The string of `node` the brace stands in: a text node's value, or a `SafePart`. */
  part: "value" | SafePart;
  at: number;
  next: number;
  escaped: boolean;
}

// Only serializer-owned link and image nodes enter this map: by node, the offsets in its alt, url
// and title of each `}` written `\}`. The default link and image writers keep their own escaping;
// their safe() call for that string adds these context-dependent escapes without changing its
// value (`withEscapedSafeBraces`).
const escapedSafeBraces = new WeakMap<object, Partial<Record<SafePart, Set<number>>>>();

function hasTextGroupCandidate(node: MathWriteNode): boolean {
  if (node.type === "math_inline") return node.value?.includes("\\text") === true;
  for (const child of node.children ?? []) {
    if (hasTextGroupCandidate(child)) return true;
  }
  return false;
}

/** Stored formulas select the math writing grammar even on a build that cannot create them. */
function holdsWrittenMath(node: MathWriteNode): boolean {
  if (node.type === "math_inline" || node.type === "math_block") return true;
  for (const child of node.children ?? []) {
    if (holdsWrittenMath(child)) return true;
  }
  return false;
}

/**
 * A markdown writer's `root` handler: `root`, after the tree's formula boundaries are written
 * (`writeMathBoundaries`), each digit that opens a text right after a formula is given its
 * reference (`writeDigitsAfterFormulas`), and attention runs in a document holding a formula
 * are flanked both where marks fuse and at a mark's outer edge (`flankFusedRuns`), whose
 * strong and emphasis handlers write a span the alternate markers spell with its own marker,
 * with link and image handlers that add the alt, url and title escapes the boundaries need
 * (`withEscapedSafeBraces`). A writer's options replace an extension's handler of the same type,
 * and both entry points give their writer a `root` handler (`hardBreakHandlers` in
 * ./hard-break-before-html.ts), which composes this one around its own.
 */
export function withMathBoundaries(root: Handle, keepsCodeLine: (line: string) => boolean): Handle {
  return (node, parent, state, info) => {
    if (edgeSpaceStandIns !== undefined)
      restoreEdgeSpaces(node as MathWriteNode, edgeSpaceStandIns);
    const escapesDollars = state.unsafe.some(
      (pattern) => pattern.character === "$" && pattern.inConstruct === "phrasing"
    );
    const math = escapesDollars || holdsWrittenMath(node as MathWriteNode);
    if (math && !escapesDollars) state.unsafe.push({ character: "$", inConstruct: "phrasing" });
    if (math) {
      // Labels are decoded in the tree but references and definitions match as written.
      // Escape braces in both, using the same document grammar that escapes text dollars.
      const safe = state.safe;
      state.safe = (value, config) => {
        const written = safe.call(state, value, config);
        const holder = state.stack.at(-2);
        const part = state.stack.at(-1);
        return (holder === "footnoteReference" && part === "reference") ||
          (holder === "footnoteDefinition" && part === "label")
          ? written.replaceAll("}", "\\}")
          : written;
      };
    }
    // GFM's footnote writer indents every nonempty line, including a formula's whitespace-only
    // source line. Its reader takes no footnote indentation from a blank line, so those four
    // spaces would become source. Use its existing blank-line map for just those formula lines.
    const writeFootnote = state.handlers.footnoteDefinition;
    state.handlers.footnoteDefinition = (footnote, footnoteParent, footnoteState, footnoteInfo) => {
      const writeDisplay = footnoteState.handlers.math_block;
      const indentLines = footnoteState.indentLines;
      const whitespaceLines = new Set<number>();
      footnoteState.handlers.math_block = (formula, formulaParent, formulaState, formulaInfo) => {
        const written = writeDisplay(formula, formulaParent, formulaState, formulaInfo);
        let line = formulaInfo.now.line;
        for (const text of written.split(/\r\n|\r|\n/)) {
          if (/^[ \t]+$/.test(text)) whitespaceLines.add(line);
          line++;
        }
        return written;
      };
      footnoteState.indentLines = (value, map) =>
        indentLines(value, (line, index, blank) =>
          map(
            line,
            index,
            blank ||
              (footnoteState.stack.at(-1) === "footnoteDefinition" &&
                whitespaceLines.has(footnoteInfo.now.line + index) &&
                /^[ \t]+$/.test(line))
          )
        );
      try {
        return writeFootnote(footnote, footnoteParent, footnoteState, footnoteInfo);
      } finally {
        footnoteState.handlers.math_block = writeDisplay;
        footnoteState.indentLines = indentLines;
      }
    };
    state.handlers.image = withEscapedSafeBraces(state.handlers.image, defaultHandlers.image.peek);
    state.handlers.link = withEscapedSafeBraces(state.handlers.link, defaultHandlers.link.peek);
    // A code span the boundary scan reads after a formula holding an open text group is written
    // as the scan spelled it (boundaryCodeSpan); every other code span as the writer writes it.
    const writeCode = state.handlers.inlineCode as Handle & { peek?: Handle };
    state.handlers.inlineCode = Object.assign(
      (...args: Parameters<Handle>) => boundaryCodeSpans.get(args[0]) ?? writeCode(...args),
      { peek: writeCode.peek ?? defaultHandlers.inlineCode.peek }
    );
    // All textblocks and slot restarts in this write share each reader-backed line verdict.
    let codeLines: Map<string, boolean> | undefined;
    writeMathBoundaries(node as MathWriteNode, state, (line) => {
      const cached = codeLines?.get(line);
      if (cached !== undefined) return cached;
      const kept = keepsCodeLine(line);
      codeLines ??= new Map();
      codeLines.set(line, kept);
      return kept;
    });
    const holdsFormula = writeDigitsAfterFormulas(node as MathWriteNode);
    if (holdsFormula) {
      writeCellEdgeWhitespace(node as MathWriteNode);
      const hexSafe = state.safe;
      state.safe = (value, config) => decimalReferences(hexSafe.call(state, value, config));
      protectLeadingMathText(state);
      const writing = flankFusedRuns(node as MathWriteNode, state);
      if (writing !== undefined) {
        guardAttentionWriting(state, writing, parseAttentionWriting, canonicalInlineSource);
      }
    }
    return root(node, parent, state, info);
  };
}

/**
 * Writes the first character of a leading run of spaces or tabs of each table cell's own text, and
 * the last of a trailing one, as the decimal reference pmdoc writes there: GFM trims a cell's
 * edge whitespace, so written bare it would read back as no text. Whitespace at the edge of a
 * mark inside the cell is the attention planner's. Milkdown gives a cell its text inside one
 * paragraph.
 */
function writeCellEdgeWhitespace(node: MathWriteNode): void {
  if (node.type !== "tableCell") {
    for (const child of node.children ?? []) writeCellEdgeWhitespace(child);
    return;
  }
  const only = node.children?.length === 1 ? node.children[0] : undefined;
  const children = only?.type === "paragraph" ? only.children : node.children;
  if (children === undefined) return;
  for (const last of [false, true]) {
    let index = last ? children.length - 1 : 0;
    while (children[index]?.type === "text" && children[index]?.value === "")
      index += last ? -1 : 1;
    const edge = children[index];
    const value = edge?.value ?? "";
    if (edge?.type !== "text" || !(last ? /[ \t]$/ : /^[ \t]/).test(value)) continue;
    const reference = {
      type: "dispatchNumericReference",
      value: last ? value.slice(-1) : value[0],
    };
    const rest = { ...edge, value: last ? value.slice(0, -1) : value.slice(1) };
    const kept = rest.value === "" ? [] : [rest];
    children.splice(index, 1, ...(last ? [...kept, reference] : [reference, ...kept]));
  }
}

/** `written` with each hexadecimal character reference mdast-util-to-markdown wrote as the
 *  decimal one pmdoc writes for the same character. `safe` escapes a text's own `&` wherever a
 *  `#` follows it, so each `&#x` here is a reference the writer made. */
function decimalReferences(written: string): string {
  return written.replace(
    /&#x([0-9A-Fa-f]+);/g,
    (_, hex: string) => `&#${Number.parseInt(hex, 16)};`
  );
}

/**
 * Wraps a link or image writer with a `safe` that writes `\}` for each brace of the node's alt,
 * url or title that the boundary scan keeps (`escapedSafeBraces`). The wrapper preserves the
 * writer's own `peek`, using `fallbackPeek` only when it has none.
 * mdast-util-to-markdown 2.1.2's writers call `safe` two constructs above their starting stack:
 * `label` for an image's alt, `destinationLiteral` or `destinationRaw` for the url, `titleQuote`
 * or `titleApostrophe` for the title. A link's children are written in its `label` by their own
 * handlers, and a link or an image among them deeper; those calls are left as they are.
 */
function withEscapedSafeBraces(write: Handle & { peek?: Handle }, fallbackPeek: Handle): Handle {
  return Object.assign(
    (...args: Parameters<Handle>) => {
      const [node, parent, state, info] = args;
      const kept = escapedSafeBraces.get(node);
      if (kept === undefined) return write(node, parent, state, info);
      const safe = state.safe;
      const depth = state.stack.length + 2;
      state.safe = (value, config) => {
        const written = safe.call(state, value, config);
        if (state.stack.length !== depth) return written;
        const construct = state.stack[depth - 1];
        let offsets: Set<number> | undefined;
        if (construct === "label") offsets = kept.alt;
        else if (construct.startsWith("destination")) offsets = kept.url;
        else if (construct.startsWith("title")) offsets = kept.title;
        return offsets === undefined ? written : escapeKeptBraces(written, value ?? "", offsets);
      };
      try {
        return write(node, parent, state, info);
      } finally {
        state.safe = safe;
      }
    },
    { peek: write.peek ?? fallbackPeek }
  );
}

/**
 * `written`, which `safe` wrote of `value`, with a backslash before each `}` that stands for a `}`
 * of `value` at one of `offsets`: `safe` adds and drops no `}`, so the nth of each is the same.
 */
function escapeKeptBraces(written: string, value: string, offsets: Set<number>): string {
  const parts: string[] = [];
  let sourceAt = -1;
  let from = 0;
  for (let at = 0; at < written.length; at++) {
    if (written.charAt(at) !== "}") continue;
    sourceAt = value.indexOf("}", sourceAt + 1);
    if (!offsets.has(sourceAt)) continue;
    parts.push(written.slice(from, at), "\\");
    from = at;
  }
  if (parts.length === 0) return written;
  parts.push(written.slice(from));
  return parts.join("");
}

/**
 * Writes only the serializer's mdast, never the live document. Each textblock gets one scan,
 * through its marks, and each table cell a separate scan. This is pmdoc's formulaBoundaries: a
 * brace in prose, in an image's alt, or in a link's or an image's url or title can be escaped,
 * which both readers decode. A brace in another node's bytes first ends the line at the last
 * available prose space, or at code-span padding, preserving every formula byte. Only a tree
 * with no line slot writes an opener apart: a verb is split before its apparent group brace;
 * only a real open text group is spaced. Complete groups use heldTextGroups' brace rule.
 */
function writeMathBoundaries(
  root: MathWriteNode,
  state: WriterState,
  keepsCodeLine: (line: string) => boolean
): void {
  function walk(node: MathWriteNode, cell: boolean): void {
    cell ||= node.type === "tableCell";
    if (node.type === "paragraph" || node.type === "heading" || node.type === "tableCell") {
      if (!hasTextGroupCandidate(node)) return;
      const lineBreaks = !cell && (node.type !== "heading" || (node.depth ?? 1) <= 2);
      const scan = new MathBoundaryScan(cell, lineBreaks, state, keepsCodeLine);
      scan.walk(node);
      scan.finish(node);
    } else {
      for (const child of node.children ?? []) walk(child, cell);
    }
  }
  walk(root, false);
}

/**
 * Writes only the serializer's mdast, never the live document. A formula's closing `$` right
 * before an ASCII digit closes nothing (`closingDollar`), so the digit that opens a text right
 * after a formula, beside it in one parent and so with no mark syntax between them, goes into a
 * `dispatchNumericReference` node, which writes it as a numeric character reference, as pmdoc's
 * writer does (escape.go's `afterFormula`). Every other digit keeps its bytes, a price's among
 * them. Each parent's children are read once, and a parent that gives up no digit keeps its array.
 * Formula detection must not short-circuit the digit pass through later children.
 */
function writeDigitsAfterFormulas(node: MathWriteNode): boolean {
  let holdsFormula = node.type === "math_inline" || node.type === "math_block";
  const children = node.children;
  if (children === undefined) return holdsFormula;
  let written: MathWriteNode[] | undefined;
  for (const [index, child] of children.entries()) {
    if (writeDigitsAfterFormulas(child)) holdsFormula = true;
    const value = child.value ?? "";
    if (
      child.type !== "text" ||
      children[index - 1]?.type !== "math_inline" ||
      !/^[0-9]/.test(value)
    ) {
      written?.push(child);
      continue;
    }
    written ??= children.slice(0, index);
    written.push({ type: "dispatchNumericReference", value: value.charAt(0) });
    if (value.length > 1) written.push({ type: "text", value: value.slice(1) });
  }
  if (written !== undefined) node.children = written;
  return holdsFormula;
}

/**
 * One piece of a textblock's writing order, through its marks: a formula; a hard break, whose
 * line ending is real where the textblock's lines end at line endings; bytes the writer writes as
 * they are (raw HTML, a footnote call, an autolink); a code span's value, which the scan may spell
 * itself, padded with a line ending or not (`boundaryCodeSpan`); a string of a link or an image
 * the writer escapes (`withEscapedSafeBraces`); and a text, whose spaces can be prose line slots
 * (`TextEdges`).
 */
type BoundaryPiece =
  | { kind: "formula"; node: MathWriteNode }
  | { kind: "break" }
  | { kind: "verbatim"; value: string }
  | { kind: "code"; node: MathWriteNode; value: string }
  | { kind: "safe"; node: MathWriteNode; part: SafePart; value: string }
  | { kind: "text"; node: MathWriteNode; value: string; edges: TextEdges };

/** The pieces whose bytes the brace scan reads (`MathBoundaryScan.bytes`). */
type LiteralPiece = Exclude<BoundaryPiece, { kind: "formula" } | { kind: "break" }>;

/**
 * Where a text's space can be a prose line slot: at the text's start and end only where every
 * mark continues across that edge (`start`, `end`), and not at its end where the next line would
 * open a block (`blockedAfter`: a footnote definition's label, or a code fence). Where raw HTML
 * follows the text (`beforeHtml`), a line ending that ends it is written as a hard break's.
 */
interface TextEdges {
  start: boolean;
  end: boolean;
  beforeHtml: boolean;
  blockedAfter: boolean;
}

/** A prose slot: the text it stands in, that text's piece, the slot's offset in it, and the
 *  number of kept braces when the text was entered. */
interface BoundarySlot {
  piece: number;
  node: MathWriteNode;
  at: number;
  braces: number;
}

// Only serializer-owned nodes enter these weak collections. The HTML/break handlers preserve a
// soft slot's LF before HTML; the code handler writes a code span the scan read as the scan
// spelled it (boundaryCodeSpan).
const softBoundaryBreaks = new WeakSet<object>();
const boundaryCodeSpans = new WeakMap<object, string>();

export function isMathBoundarySoftBreak(node: object): boolean {
  return softBoundaryBreaks.has(node);
}

/**
 * The boundary-only fence: prefer a free one- or two-backtick run, which cannot open a fenced code
 * block at a slot's line start; otherwise use Go's longest run plus one. Until a slot is chosen,
 * `short` is false and the span uses Go's ordinary fence. Base-grammar spans use the library.
 */
function boundaryCodeFence(value: string, short = true): string {
  let longest = 0;
  let taken = 0;
  for (const match of value.matchAll(/`+/g)) {
    const width = match[0].length;
    longest = Math.max(longest, width);
    if (width <= 2) taken |= 1 << (width - 1);
  }
  if (short && (taken & 1) === 0) return "`";
  if (short && (taken & 2) === 0) return "``";
  return "`".repeat(longest + 1);
}

/**
 * One spelling for a code span read by the boundary scan. Its literal value and line endings stay
 * unchanged, as in Go. A chosen prose slot or padding uses boundaryCodeFence's short fence;
 * otherwise it uses Go's ordinary fence. Padding is a leading line ending and trailing space,
 * accepted only after every written value line passes the same judgement as Go (paddedSpelling).
 */
function boundaryCodeSpan(
  value: string,
  padded: boolean,
  short = false
): { written: string; fence: string } {
  const fence = boundaryCodeFence(value, short);
  const spaced =
    !padded &&
    /[^ \r\n]/.test(value) &&
    ((/^[ \r\n]/.test(value) && /[ \r\n]$/.test(value)) || /^`|`$/.test(value));
  const space = spaced ? " " : "";
  const close = `${padded ? " " : space}${fence}`;
  return { written: `${fence}${padded ? "\n" : space}${value}${close}`, fence };
}

/**
 * Same ordered rewrite as pmdoc's writtenApart. Each literal part goes through verbSpelling's
 * existing delimiter choice and splits: copying an unsafe raw delimiter could add a brace the
 * dollar scan would count. Only openers outside closed verb content receive a space.
 */
function writtenApart(source: string, offsets: number[], cell: boolean): string {
  if (offsets.length === 0) return source;
  const parts: string[] = [];
  let written = 0;
  let next = 0;
  const taken = new VerbTaken();
  eachVerb(source, (verb) => {
    while (next < offsets.length && offsets[next] < verb.start) {
      const at = offsets[next++];
      parts.push(source.slice(written, at), " ");
      written = at;
    }
    if (verb.end < 0) {
      taken.add(verb.delimiter.charCodeAt(0));
      return;
    }
    let start = verb.at + verb.openingWidth;
    const end = verb.end - verb.width;
    if (next === offsets.length || offsets[next] < start || offsets[next] >= end) return;
    parts.push(source.slice(written, verb.start));
    const argument = boundaryVerbArgument(source, verb.start);
    if (argument) parts.push("{");
    const opener = source.slice(verb.start, verb.at);
    while (next < offsets.length && offsets[next] < end) {
      const at = offsets[next++];
      parts.push(verbSpelling(opener, verb.delimiter, source.slice(start, at), cell, taken));
      start = at;
    }
    parts.push(verbSpelling(opener, verb.delimiter, source.slice(start, end), cell, taken));
    if (argument) parts.push("}");
    written = verb.codePointEnd;
  });
  for (const at of offsets.slice(next)) {
    parts.push(source.slice(written, at), " ");
    written = at;
  }
  parts.push(source.slice(written));
  return parts.join("");
}

/** Keep a verb after a control word, `^` or `_` as one argument when splitting its content. */
function boundaryVerbArgument(source: string, start: number): boolean {
  let at = start;
  while (at > 0 && /[ \t\r\n]/.test(source.charAt(at - 1))) at--;
  if (at > 0 && (source.charAt(at - 1) === "^" || source.charAt(at - 1) === "_"))
    return backslashesBefore(source, at - 1) % 2 === 0;
  const end = at;
  while (at > 0 && controlWordLetter.test(source.charAt(at - 1))) at--;
  return (
    at < end &&
    at > 0 &&
    source.charAt(at - 1) === "\\" &&
    backslashesBefore(source, at - 1) % 2 === 0
  );
}

class MathBoundaryScan {
  private readonly stack: (BoundaryOpen & { piece: number })[] = [];
  private readonly braces: BoundaryBrace[] = [];
  private readonly apart = new Map<MathWriteNode, number[]>();
  private readonly pieces: BoundaryPiece[] = [];
  private readonly lines = new Map<MathWriteNode, number[]>();
  private readonly slottedCodes = new WeakSet<object>();
  private reading = false;
  private heldCount = 0;
  // The written padded spelling of the code span the scan reads (boundaryCodeSpan), null where its
  // value lines refuse padding, and undefined until a closer in it needs padding.
  private paddedCode: string | null | undefined;
  private index = 0;
  private slot: BoundarySlot | undefined;
  private restart: { piece: number; from: number } | undefined;

  constructor(
    private readonly cell: boolean,
    private readonly lineBreaks: boolean,
    private readonly state: WriterState,
    private readonly keepsCodeLine: (line: string) => boolean
  ) {}

  // Flatten only the writer's existing nodes, not their bytes. Restarting at a slot then uses
  // this same brace scan, and each restarted interval ends before the next interval starts.
  walk(
    node: MathWriteNode,
    next?: MathWriteNode,
    startSlot = true,
    endSlot = true,
    definitionAfter = false
  ): void {
    switch (node.type) {
      case "math_inline":
        this.pieces.push({ kind: "formula", node });
        return;
      case "text":
        this.pieces.push({
          kind: "text",
          node,
          value: node.value ?? "",
          edges: {
            start: startSlot,
            end: endSlot,
            beforeHtml: next?.type === "html",
            blockedAfter:
              definitionAfter ||
              (next?.type === "inlineCode" &&
                next.value?.includes("\n") === true &&
                boundaryCodeFence(next.value).length >= 3 &&
                !next.value.slice(0, next.value.indexOf("\n")).includes("`")),
          },
        });
        return;
      case "inlineCode":
        this.pieces.push({ kind: "code", node, value: node.value ?? "" });
        return;
      case "html":
        this.pieces.push({ kind: "verbatim", value: node.value ?? "" });
        return;
      case "break":
        this.pieces.push({ kind: "break" });
        return;
      case "image":
        this.pieces.push({ kind: "safe", node, part: "alt", value: node.alt ?? "" });
        this.resource(node);
        return;
      case "footnoteReference":
        this.pieces.push({ kind: "verbatim", value: this.footnoteCall(node) });
        return;
      case "link": {
        const text = node.children?.length === 1 ? node.children[0] : undefined;
        const value = text?.type === "text" ? text.value : undefined;
        const url = node.url ?? "";
        const autolink =
          !node.title &&
          value !== undefined &&
          (value === url || `mailto:${value}` === url) &&
          /^[a-z][a-z+.-]+:/i.test(url) &&
          !/[\0- <>\u007F]/.test(url);
        if (autolink) {
          // mdast-util-to-markdown 2.1.2 doubles backslashes before punctuation even in an
          // autolink. Its reader takes these bytes literally, including the resulting braces.
          const written = url.replace(/\\(?=[!-/:-@[-`{-~])/g, "\\\\");
          this.pieces.push({ kind: "verbatim", value: `<${written}>` });
          return;
        }
        this.children(node);
        this.resource(node);
        return;
      }
      default: {
        const block =
          node.type === "paragraph" || node.type === "heading" || node.type === "tableCell";
        const transparent = node.type === "proofMark" || node.type === "dispatchMark";
        this.children(node, block || transparent);
      }
    }
  }

  private children(node: MathWriteNode, freeEdges = false): void {
    const children = node.children ?? [];
    for (const [index, child] of children.entries())
      this.walk(
        child,
        children[index + 1],
        freeEdges || index > 0,
        freeEdges || index + 1 < children.length,
        children[index + 1]?.type === "footnoteReference" &&
          children[index + 2]?.type === "text" &&
          (children[index + 2].value?.startsWith(":") ?? false)
      );
  }

  private resource(node: MathWriteNode): void {
    this.pieces.push({ kind: "safe", node, part: "url", value: node.url ?? "" });
    this.pieces.push({ kind: "safe", node, part: "title", value: node.title ?? "" });
  }

  private bytes(piece: LiteralPiece, from: number): void {
    const value = piece.kind === "code" ? this.codeValue(piece) : piece.value;
    const beforeHtml = piece.kind === "text" && piece.edges.beforeHtml;
    this.paddedCode = undefined;
    if (piece.kind === "text" && this.reading && this.lineBreaks) {
      const { edges } = piece;
      let at = value.lastIndexOf(" ");
      if (at === value.length - 1 && (edges.blockedAfter || !edges.end))
        at = at === 0 ? -1 : value.lastIndexOf(" ", at - 1);
      if (at === 0 && !edges.start) at = -1;
      // Go writes a text LF as a hard break. Before HTML the default browser writer would
      // replace it with a space. Keep it as a possible hard-line slot instead.
      if (beforeHtml && value.endsWith("\n")) at = value.length - 1;
      if (at >= from)
        this.slot = { piece: this.index, node: piece.node, at, braces: this.braces.length };
    }
    let start = from;
    for (;;) {
      let newline = this.lineBreaks ? value.indexOf("\n", start) : -1;
      if (beforeHtml && newline === value.length - 1) newline = -1;
      const end = newline < 0 ? value.length : newline;
      if (this.reading) {
        textGroupBraces(value.slice(start, end), false, (at, code) => {
          if (!this.reading || this.restart !== undefined) return;
          if (code === 123)
            this.stack.push({ at: -1, held: false, first: -1, last: -1, piece: this.index });
          else this.close(piece, start + at);
        });
      }
      if (newline < 0) return;
      this.endLine();
      start = end + 1;
    }
  }

  private formula(node: MathWriteNode): void {
    const source = canonicalInlineSource(node.value ?? "", this.cell);
    node.value = source;
    if (source === "") return;
    this.reading = true;
    let own = 0;
    textGroupBraces(source, false, (at, code) => {
      if (this.restart !== undefined) return;
      if (code === 123) {
        this.stack.push({
          formula: node,
          at,
          held: false,
          first: -1,
          last: -1,
          piece: this.index,
        });
        own++;
      } else if (own > 0) {
        this.stack.pop();
        own--;
      } else this.close();
    });
    if (this.restart !== undefined) return;
    for (let top = this.stack.length - own; top < this.stack.length; top++) {
      const opener = this.stack[top];
      opener.held =
        opensTextGroup(source, opener.at) && backslashesBefore(source, opener.at - 5) % 2 === 0;
      if (opener.held) this.heldCount++;
    }
  }

  /**
   * The call `[^label]` as the footnote writer writes it (mdast-util-gfm-footnote 2.1.0's
   * footnoteReference): the label through the writer's own `safe`, inside the constructs that
   * writer enters, so every backslash it doubles and the math grammar's brace escape
   * (withMathBoundaries) are in the bytes the scan reads, as pmdoc reads escapeFootnoteLabel's.
   */
  private footnoteCall(node: MathWriteNode): string {
    const exit = this.state.enter("footnoteReference");
    const subexit = this.state.enter("reference");
    const association = { identifier: node.identifier ?? "", label: node.label };
    const label = this.state.safe(this.state.associationId(association), {
      before: "[^",
      after: "]",
    });
    subexit();
    exit();
    return `[^${label}]`;
  }

  // A code span reached while a formula holds an open group is written with Go's literal lines.
  // When its closer uses a prose slot, keep the short fence on the visit after the slot restart.
  private codeValue(piece: Extract<BoundaryPiece, { kind: "code" }>): string {
    const slotted = this.slottedCodes.has(piece.node);
    if (!slotted && (!this.reading || this.heldCount === 0 || !this.lineBreaks)) {
      boundaryCodeSpans.delete(piece.node);
      return piece.value;
    }
    const spelled = boundaryCodeSpan(piece.value, false, slotted);
    boundaryCodeSpans.set(piece.node, spelled.written);
    return piece.value;
  }

  // Judge every value line as written after padding, including the last with its space and fence.
  // No line ending becomes a space. The per-write callback caches verdicts across slot restarts.
  private paddedSpelling(piece: Extract<BoundaryPiece, { kind: "code" }>): string | null {
    if (!this.lineBreaks) return null;
    if (this.paddedCode === undefined) {
      this.paddedCode = null;
      if (/[^ \n]/.test(piece.value)) {
        const { written, fence } = boundaryCodeSpan(piece.value, true, true);
        const lines = piece.value.split(/\r\n?|\n/);
        if (
          lines.every((line, index) =>
            this.keepsCodeLine(index === lines.length - 1 ? `${line} ${fence}` : line)
          )
        )
          this.paddedCode = written;
      }
    }
    return this.paddedCode;
  }

  private close(piece?: LiteralPiece, at = 0): void {
    const opener = this.stack[this.stack.length - 1];
    if (opener === undefined) return;
    if ((piece?.kind === "text" || piece?.kind === "safe") && this.heldCount > 0) {
      const index = this.braces.length;
      const part = piece.kind === "safe" ? piece.part : "value";
      this.braces.push({ node: piece.node, part, at, next: -1, escaped: false });
      if (opener.first < 0) opener.first = index;
      else this.braces[opener.last].next = index;
      opener.last = index;
      return;
    }
    if (!opener.held) {
      for (let brace = opener.first; brace >= 0; brace = this.braces[brace].next)
        this.braces[brace].escaped = true;
      this.stack.pop();
      return;
    }
    let first = -1;
    while (this.stack.length > 0) {
      const open = this.stack[this.stack.length - 1];
      if (open.held) {
        if (this.slot !== undefined && this.slot.piece > open.piece) {
          if (piece?.kind === "code") this.slottedCodes.add(piece.node);
          this.endLineAtSlot(this.slot);
          return;
        }
        const padded = piece?.kind === "code" ? this.paddedSpelling(piece) : null;
        if (piece?.kind === "code" && padded !== null) {
          // The node's value gains the padding's line ending too, so the HTML handlers that read
          // which line a node ends (./hard-break-before-html.ts) see the line it opens.
          boundaryCodeSpans.set(piece.node, padded);
          piece.node.value = `\n${piece.value} `;
          this.endLine();
          return;
        }
        if (open.first >= 0) {
          if (first >= 0) this.braces[open.last].next = first;
          first = open.first;
        }
        const formula = open.formula as MathWriteNode;
        let offsets = this.apart.get(formula);
        if (offsets === undefined) {
          offsets = [];
          this.apart.set(formula, offsets);
        }
        offsets.push(open.at);
        this.heldCount--;
        if (this.heldCount > 0) {
          // Keep earlier text braces escaped while a held opener lies below this one. Only
          // the unescapable trigger closes the newly written-apart group.
          for (let brace = first; brace >= 0; brace = this.braces[brace].next)
            this.braces[brace].escaped = true;
          this.stack.pop();
          return;
        }
      }
      this.stack.pop();
      if (first < 0) return;
      first = this.braces[first].next;
    }
  }

  private endLineAtSlot(slot: BoundarySlot): void {
    const { node } = slot;
    let cut = slot.braces;
    while (
      cut < this.braces.length &&
      this.braces[cut].node === node &&
      this.braces[cut].part === "value" &&
      this.braces[cut].at < slot.at
    )
      cut++;
    for (const opener of this.stack) {
      for (let brace = opener.first; brace >= 0; brace = this.braces[brace].next)
        if (brace < cut) this.braces[brace].escaped = true;
    }
    this.braces.length = cut;
    for (let index = slot.piece + 1; index <= this.index; index++) {
      const piece = this.pieces[index];
      if (piece.kind === "formula") this.apart.delete(piece.node);
    }
    let offsets = this.lines.get(node);
    if (offsets === undefined) {
      offsets = [];
      this.lines.set(node, offsets);
    }
    offsets.push(slot.at);
    this.stack.length = 0;
    this.heldCount = 0;
    this.reading = false;
    this.slot = undefined;
    this.restart = { piece: slot.piece, from: slot.at + 1 };
  }

  private endLine(): void {
    for (const opener of this.stack) {
      for (let brace = opener.first; brace >= 0; brace = this.braces[brace].next)
        this.braces[brace].escaped = true;
    }
    this.stack.length = 0;
    this.heldCount = 0;
    this.reading = false;
    this.slot = undefined;
  }

  finish(root: MathWriteNode): void {
    let from = 0;
    for (this.index = 0; this.index < this.pieces.length; ) {
      const piece = this.pieces[this.index];
      switch (piece.kind) {
        case "formula":
          this.formula(piece.node);
          break;
        case "break":
          if (this.lineBreaks) this.endLine();
          break;
        default:
          this.bytes(piece, from);
      }
      if (this.restart !== undefined) {
        this.index = this.restart.piece;
        from = this.restart.from;
        this.restart = undefined;
      } else {
        this.index++;
        from = 0;
      }
    }
    this.endLine();
    for (const [formula, offsets] of this.apart)
      formula.value = writtenApart(formula.value ?? "", offsets.reverse(), this.cell);
    const escapes = new Map<MathWriteNode, Set<number>>();
    for (const brace of this.braces) {
      if (!brace.escaped) continue;
      if (brace.part !== "value") {
        let kept = escapedSafeBraces.get(brace.node);
        if (kept === undefined) {
          kept = {};
          escapedSafeBraces.set(brace.node, kept);
        }
        let offsets = kept[brace.part];
        if (offsets === undefined) {
          offsets = new Set();
          kept[brace.part] = offsets;
        }
        offsets.add(brace.at);
        continue;
      }
      let offsets = escapes.get(brace.node);
      if (offsets === undefined) {
        offsets = new Set();
        escapes.set(brace.node, offsets);
      }
      offsets.add(brace.at);
    }
    const lines = this.lines;
    function split(parent: MathWriteNode): void {
      let children: MathWriteNode[] | undefined;
      for (const [index, child] of (parent.children ?? []).entries()) {
        const kept = escapes.get(child);
        const slots = lines.get(child);
        if (kept === undefined && slots === undefined) {
          split(child);
          children?.push(child);
          continue;
        }
        children ??= parent.children?.slice(0, index) ?? [];
        const value = child.value ?? "";
        const breaks = new Set(slots);
        let written = 0;
        for (let at = 0; at < value.length; at++) {
          if (kept?.has(at)) {
            if (at > written) children.push({ type: "text", value: value.slice(written, at) });
            children.push({ type: "dispatchMathBrace", value: "}" });
            written = at + 1;
          } else if (breaks.has(at)) {
            if (at > written) children.push({ type: "text", value: value.slice(written, at) });
            if (at === value.length - 1 && parent.children?.[index + 1]?.type === "html") {
              const br = { type: "break" };
              if (value.charAt(at) === " ") softBoundaryBreaks.add(br);
              children.push(br);
            } else children.push({ type: "text", value: "\n" });
            written = at + 1;
          }
        }
        if (written < value.length) children.push({ type: "text", value: value.slice(written) });
      }
      if (children !== undefined) parent.children = children;
    }
    if (escapes.size > 0 || lines.size > 0) split(root);
  }
}

/**
 * One line's dollar tries share its source and held-group index, measured in UTF-16 units from
 * `from`. A try records the ends of groups it skips. If it fails, a later opener inside a skipped
 * group must still be tried, but fails on reaching that group's end: the remaining scan is the
 * earlier try's. A successful try consumes its groups, so later tries cannot reach their ends.
 * These stops keep nested failed tries linear without hiding formulas such as `$\text{$x$}`.
 */
interface DollarLine {
  from: number;
  text: string;
  held: Map<number, number> | undefined;
  passed: Set<number> | undefined;
}

const dollarLines = new WeakMap<TokenizeContext, DollarLine>();

/**
 * Returns the first `$` outside backslash pairs and held text groups, or -1 if that dollar cannot
 * close or the line ends first. Whitespace before it or an ASCII digit after it fails the try;
 * neither permits searching for a later closer. This is pmdoc's closingDollar rule too.
 */
function closingDollar(line: DollarLine, at: number): number {
  const { text, held } = line;
  let end = at + 1;
  while (end < text.length && text.charCodeAt(end) !== 36) {
    const code = text.charCodeAt(end);
    const close = code === 92 ? held?.get(end) : undefined;
    if (close !== undefined) {
      line.passed ??= new Set();
      line.passed.add(close);
      end = close;
    } else if (code === 92) {
      end += 2;
    } else {
      end++;
      if (code === 125 && line.passed?.has(end)) return -1;
    }
  }
  if (end >= text.length || whitespace(text.charCodeAt(end - 1))) return -1;
  const next = text.charCodeAt(end + 1);
  return next >= 48 && next <= 57 ? -1 : end;
}

// The token owns its source. Markdown never interprets escapes, marks or HTML inside it. A `$`
// opens a formula as Pandoc 3.9's tex_math_dollars reads it, as pmdoc's mathInlineParser does:
// where the try from it fails (`closingDollar`), the `$` is text, and a later `$` may open. A `$`
// right after the closing dollar of a formula opens as any other does: `$x$$y$` is the formulas
// `x` and `y`.
const inline: Tokenizer = function (effects, ok, nok) {
  // A `$` written as a backslash escape is text, as one written as a character reference is, and
  // keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text `a$`
  // and the formula `y`. A formula's closing dollar, which that formula took, keeps none from
  // opening either. Only a text `$` written bare keeps it from opening.
  const last = this.events[this.events.length - 1];
  const exited = last?.[0] === "exit" ? last[1].type : undefined;
  if (this.previous === 36 && exited !== "characterEscape" && exited !== "dispatchMathInline")
    return nok;
  const context = this;
  const from = context.now().offset;
  const known = dollarLines.get(context);
  // How many characters of the formula's source are left to consume.
  let rest = 0;
  if (known !== undefined && from >= known.from && from < known.from + known.text.length)
    return start;
  return effects.check({ partial: true, tokenize: readLine }, start, nok);
  /** Reads the line from this `$` to its end into a new `DollarLine`; the check consumes nothing. */
  function readLine(effects: Effects, done: State): State {
    const token = effects.enter("dispatchMathLine");
    return read;
    function read(code: Code): State | undefined {
      if (!ending(code)) {
        effects.consume(code);
        return read;
      }
      effects.exit("dispatchMathLine");
      const text = context.sliceSerialize(token);
      dollarLines.set(context, { from, text, held: heldTextGroups(text), passed: undefined });
      return done(code);
    }
  }
  function start(code: Code): State | undefined {
    const line = dollarLines.get(context) as DollarLine;
    const at = from - line.from;
    const first = line.text.charCodeAt(at + 1);
    if (at + 1 >= line.text.length || whitespace(first) || first === 36) return nok(code);
    const closer = closingDollar(line, at);
    if (closer < 0) return nok(code);
    rest = closer - at - 1;
    effects.enter("dispatchMathInline");
    effects.consume(code);
    return source;
  }
  function source(code: Code): State | undefined {
    effects.consume(code);
    // A tab's virtual spaces stand for no character of the line's text.
    if (code !== -1) rest--;
    return rest === 0 ? closing : source;
  }
  function closing(code: Code): State | undefined {
    effects.consume(code);
    effects.exit("dispatchMathInline");
    return ok;
  }
};

// The standard flow tokenizer handles container prefixes, lazy lines and interruption.
// A lookahead limits its opener to two or more dollars on a line of their own.
const displayFence: Tokenizer = (effects, ok, nok) => {
  let dollars = 0;
  let spacing = false;
  return start;
  function start(code: Code): State | undefined {
    effects.enter("dispatchMathBlock");
    return fence(code);
  }
  function fence(code: Code): State | undefined {
    if (code === 36 && !spacing) {
      dollars++;
    } else if (dollars >= 2 && (code === 32 || code === -2 || code === -1)) {
      spacing = true;
    } else if (dollars >= 2 && ending(code)) {
      effects.exit("dispatchMathBlock");
      return ok(code);
    } else {
      return nok(code);
    }
    effects.consume(code);
    return fence;
  }
};
const standardFlow = (math().flow as Record<number, Construct>)[36];
const displayFlow: Construct = {
  ...standardFlow,
  tokenize(effects, ok, nok) {
    return effects.check(
      { tokenize: displayFence, partial: true },
      (code) => standardFlow.tokenize.call(this, effects, ok, nok)(code),
      nok
    );
  },
};

const fromMarkdown: FromMarkdownExtension = {
  enter: {
    dispatchMathInline(token) {
      this.enter({ type: "math_inline", value: "" }, token);
    },
  },
  exit: {
    dispatchMathInline(token) {
      const node = this.stack[this.stack.length - 1] as MathLiteral;
      const value = this.sliceSerialize(token).slice(1, -1);
      // A cell's reader takes one backslash off each `\|` of a formula's source, as
      // mdast-util-gfm-table's exitCodeText does for code and GFM does for a cell's content.
      node.value = this.data.inTable
        ? value.replace(/\\([\\|])/g, (pair, char: string) => (char === "|" ? char : pair))
        : value;
      this.exit(token);
    },
    // Go's reader keeps a display formula's lines as they stand, each with its line ending, and
    // takes off only the last line's line feed (parse.go's mathBlock): mdast-util-math's
    // exitMathFlow takes off a last CR LF whole, and with it a source's last CR, which the
    // writer's line feed after it joins into one CR LF.
    mathFlow(token) {
      const value = this.resume().replace(/^(\r?\n|\r)/, "");
      const node = this.stack[this.stack.length - 1] as MathLiteral;
      this.exit(token);
      node.value = value.endsWith("\n") ? value.slice(0, -1) : value;
      this.data.mathFlowInside = undefined;
    },
  },
};

export function remarkMath(this: Processor, { enabled = true } = {}): Transformer<Root, Root> {
  const data = this.data();
  if (enabled) {
    data.micromarkExtensions ??= [];
    data.micromarkExtensions.push({
      text: { 36: { name: "dispatchMathInline", tokenize: inline } },
      flow: { 36: displayFlow },
    });
    data.fromMarkdownExtensions ??= [];
    data.fromMarkdownExtensions.push(mathFromMarkdown(), fromMarkdown);
  }
  // The formula boundaries are written from the writer's own `root` handler, which
  // `withMathBoundaries` wraps: a writer's options replace an extension's `root`.
  data.toMarkdownExtensions ??= [];
  data.toMarkdownExtensions.push({
    handlers: {
      dispatchMathBrace: Object.assign(() => "\\}", { peek: () => "\\" }),
      // A character the writer must reference, as pmdoc's numericEntity writes it: the digit right
      // after a formula (`writeDigitsAfterFormulas`) and text beside an attention run, fused or
      // at a mark's outer edge (`flankFusedRuns`). Each reference names one complete code point.
      dispatchNumericReference: Object.assign(
        (node: Literal) => `&#${node.value.codePointAt(0)};`,
        { peek: () => "&" }
      ),
      // Each reader reads U+0000 as U+FFFD (CommonMark §2.3), so both formula writers write a
      // source's U+0000 as U+FFFD, as pmdoc's nulsWrittenTree does after the canonical form.
      math_inline: (node, _parent, state) => {
        // The canonical source reads back as itself; the live editor keeps the source as typed.
        const cell = state.stack.includes("tableCell");
        const value = canonicalInlineSource((node as MathLiteral).value ?? "", cell);
        const written = (cell ? escapeCellPipes(value) : value).replaceAll("\u0000", "\uFFFD");
        return value === "" ? "" : `$${written}$`;
      },
      math_block: (node) => {
        const value = ((node as MathLiteral).value ?? "").replaceAll("\u0000", "\uFFFD");
        let width = 2;
        for (const run of value.matchAll(/\$+/g)) width = Math.max(width, run[0].length + 1);
        const fence = "$".repeat(width);
        return value === "" ? `${fence}\n${fence}` : `${fence}\n${value}\n${fence}`;
      },
    },
    unsafe: enabled ? [{ character: "$", inConstruct: "phrasing" }] : [],
  });
  return function transform(tree: Root): void {
    if (!enabled) return;
    function walk(node: { type: string; lang?: string | null; children?: unknown[] }): void {
      if (node.type === "math" || (node.type === "code" && node.lang === "math"))
        node.type = "math_block";
      for (const child of node.children ?? []) walk(child as typeof node);
    }
    walk(tree);
  };
}

function mathSchema(name: "math_inline" | "math_block") {
  const inline = name === "math_inline";
  return $nodeSchema(name, () => {
    const spec: NodeSchema = {
      group: inline ? "inline" : "block",
      inline,
      // No atom: the caret enters an inline formula's source. `mathInputPlugin` gives it marks.
      content: "text*",
      // Raw formula text takes no marks; surrounding marks belong to the inline node itself.
      marks: "",
      code: true,
      defining: true,
      parseDOM: [
        { tag: `${inline ? "span" : "div"}[data-math]`, contentElement: "[data-math-source]" },
      ],
      toDOM: () => [
        inline ? "span" : "div",
        { "data-math": inline ? "inline" : "block" },
        ["span", { "data-math-source": "" }, 0],
      ],
      parseMarkdown: {
        match: (node: { type: string }) => node.type === name,
        runner: (state, node, type) => {
          const source = (node as unknown as MathLiteral).value;
          state.addNode(type, undefined, source ? [type.schema.text(source)] : []);
        },
      },
      toMarkdown: {
        match: (node: { type: { name: string } }) => node.type.name === name,
        runner: (state, node) => {
          if (inline && emptyInlineFormula(node)) return;
          state.addNode(name, undefined, node.textContent);
        },
      },
    };
    return inline ? spec : withBlockIdSpec(spec);
  });
}

export const mathSchemas = [mathSchema("math_inline"), mathSchema("math_block")].flat();

/** A typed closing dollar can finish an inline formula. Never interpret text inside code or math. */
export const mathInputPlugin = (schema: BlockSchema | undefined) =>
  $prose(() => {
    const enabled = mathCreatable(schema);
    return new Plugin({
      // ProseMirror's AddMarkStep marks only atoms among inline nodes, so each mark a step adds
      // also goes on the formulas wholly inside the step's range, as it would on an atom.
      // RemoveMarkStep already takes a mark off every inline node it covers. The preset's code
      // command still formats prose, but cannot turn a formula into code.
      appendTransaction(transactions, _oldState, state) {
        // Each added mark's range, in the coordinates of the final document.
        const added: { from: number; to: number; mark: Mark }[] = [];
        for (const transaction of transactions) {
          for (const range of added) {
            range.from = transaction.mapping.map(range.from, 1);
            range.to = transaction.mapping.map(range.to, -1);
          }
          for (const [index, step] of transaction.steps.entries()) {
            if (!(step instanceof AddMarkStep) || step.mark.type.name === "inlineCode") continue;
            const after = transaction.mapping.slice(index + 1);
            added.push({
              from: after.map(step.from, 1),
              to: after.map(step.to, -1),
              mark: step.mark,
            });
          }
        }
        if (added.length === 0) return null;
        const tr = state.tr;
        for (const { from, to, mark } of added) {
          tr.doc.nodesBetween(from, to, (node, pos, parent) => {
            if (node.type.name !== "math_inline") return true;
            if (
              pos >= from &&
              pos + node.nodeSize <= to &&
              parent?.type.allowsMarkType(mark.type) &&
              !mark.isInSet(node.marks)
            )
              tr.addNodeMark(pos, mark);
            return false;
          });
        }
        return tr.docChanged ? tr : null;
      },
      props: {
        handleTextInput(view, from, to, text) {
          if (!enabled || text !== "$" || !view.editable) return false;
          const $from = view.state.doc.resolve(from);
          const parent = $from.parent;
          if (
            !parent.isTextblock ||
            parent.type.spec.code ||
            (view.state.storedMarks ?? $from.marks()).some(
              (mark) => mark.type.name === "inlineCode"
            )
          )
            return false;
          const before = parent.textBetween(0, $from.parentOffset, "\ufffc", "\ufffc");
          // A single closing dollar can finish an inline formula, never a display fence.
          // Backslash belongs only to the escape arm, so a failed suffix has no ambiguous
          // partitions. Each attempt stops at the next unescaped dollar or line ending.
          const match = /(?:^|[^\\$])(\$(?:\\.|[^\\$\n])+)$/.exec(before);
          if (!match) return false;
          const raw = match[1].slice(1);
          if (
            whitespace(raw.charCodeAt(0)) ||
            whitespace(raw.charCodeAt(raw.length - 1)) ||
            /^\d/.test(
              parent.textBetween(
                $from.parentOffset,
                Math.min($from.parentOffset + 1, parent.content.size)
              )
            )
          )
            return false;
          const start = from - match[1].length;
          let code = false;
          view.state.doc.nodesBetween(start, to, (node) => {
            if (
              node.isInline &&
              (!node.isText || node.marks.some((mark) => mark.type.name === "inlineCode"))
            )
              code = true;
            return !code;
          });
          if (code) return false;
          const node = view.state.schema.nodes.math_inline.create(
            null,
            view.state.schema.text(raw),
            view.state.storedMarks ?? $from.marks()
          );
          const tr = view.state.tr.replaceWith(start, to, node);
          tr.setSelection(TextSelection.create(tr.doc, start + node.nodeSize));
          view.dispatch(tr);
          return true;
        },
        handleKeyDown(view, event) {
          if (
            !enabled ||
            event.key !== "Enter" ||
            event.shiftKey ||
            event.ctrlKey ||
            event.metaKey ||
            event.altKey ||
            !view.editable
          )
            return false;
          const { $from, empty } = view.state.selection;
          if (
            !empty ||
            $from.parent.type.name !== "paragraph" ||
            !/^(?:\$\$|```math)\s*$/.test($from.parent.textContent)
          )
            return false;
          const tr = view.state.tr.setBlockType(
            $from.before(),
            $from.after(),
            view.state.schema.nodes.math_block
          );
          tr.delete($from.start(), $from.end());
          view.dispatch(tr);
          return true;
        },
      },
    });
  });
