import { Fragment, type Mark, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, TextSelection } from "@milkdown/kit/prose/state";
import { AddMarkStep } from "@milkdown/kit/prose/transform";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { $nodeSchema, $prose } from "@milkdown/kit/utils";
import type { Literal, Root } from "mdast";
import type { Extension as FromMarkdownExtension } from "mdast-util-from-markdown";
import { mathFromMarkdown } from "mdast-util-math";
import { math } from "micromark-extension-math";
import type {
  Code,
  Construct,
  Effects,
  State,
  TokenizeContext,
  Tokenizer,
} from "micromark-util-types";
import type { Processor, Transformer } from "unified";
import { type BlockSchema, creatable } from "./block-schema";
import { withBlockIdSpec } from "./editor/schema/block-ids";

interface MathLiteral extends Literal {
  type: "math_inline" | "math_block";
}

declare module "mdast" {
  interface PhrasingContentMap {
    math_inline: MathLiteral;
    dispatchMathBrace: Literal & { type: "dispatchMathBrace" };
  }
  interface RootContentMap {
    math_block: MathLiteral;
    dispatchMathBrace: Literal & { type: "dispatchMathBrace" };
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
 * Follows pmdoc's CanonicalInlineSource; its testdata/math-canonical-source.json holds the shared
 * rows. The live editor keeps a source as typed.
 */
export function canonicalInlineSource(source: string, cell = false): string {
  let line = trimInlineSource(withoutComments(source));
  // The one line can close a `\verb` a line ending cut, at its end: trim that line too.
  if (/[\n\r]/.test(line)) line = trimInlineSource(oneLineSource(line));
  line = escapedDollars(trimInlineSource(respelledVerbs(line, cell)));
  return settledOpenVerbs(cell && line.includes("|") ? cellVerts(line) : line);
}

/** `source` with each dollar unescapedDollars finds written with a backslash before it. */
function escapedDollars(source: string): string {
  let written = "";
  let from = 0;
  for (const { at, replacement } of unescapedDollars(source)) {
    written += `${source.slice(from, at)}\\${replacement}`;
    from = at + 1;
  }
  return from === 0 ? source : written + source.slice(from);
}

/**
 * `source` with each `|` that ends an odd run of backslashes written, with that last backslash,
 * `\Vert`, and a space after it where a letter or `@` follows.
 */
function cellVerts(source: string): string {
  let verts = "";
  let written = 0;
  let backslashes = 0;
  for (let index = 0; index < source.length; index++) {
    const char = source.charAt(index);
    if (char === "|" && backslashes % 2 === 1) {
      const space = controlWordLetter.test(source.charAt(index + 1)) ? " " : "";
      verts += `${source.slice(written, index - 1)}\\Vert${space}`;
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
 * the source, which the taken one would close on the next read (a `\verb` that only the join makes
 * is not read: pmdoc's `CanonicalInlineSource`); a U+2028 or U+2029 that line keeps ends a line
 * there, as `respelledVerbs` reads it.
 */
function oneLineSource(source: string): string {
  const verbs: VerbToken[] = [];
  eachVerb(source, (verb) => {
    verbs.push(verb);
  });
  // The delimiters of the unclosed verbs before `index` on the line being written.
  const open = new Set<string>();
  let line = "";
  let written = 0;
  let next = 0;
  for (let index = 0; index < source.length; ) {
    const verb = verbs[next];
    if (verb?.start === index) {
      next++;
      if (verb.end < 0) {
        open.add(verb.delimiter);
      } else {
        if (verb.delimiter === "\n" || verb.delimiter === "\r") {
          const content = verbContent(source, verb);
          const delimiter = freeVerbDelimiter(content, true, open);
          line += `${source.slice(written, verb.at)}${delimiter}${content}${delimiter}`;
          written = verb.end;
        } else if (verb.delimiter === "\u2028" || verb.delimiter === "\u2029") {
          open.clear();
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
    while (end < source.length && whiteSpace.test(source.charAt(end))) {
      const space = source.charAt(end);
      breaks ||= space === "\n" || space === "\r";
      ends ||= space === "\u2028" || space === "\u2029";
      end++;
    }
    if (breaks) {
      line += `${source.slice(written, index)} `;
      written = end;
    } else if (ends) {
      open.clear();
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
 * backslash, `at` its delimiter, of `width` units, and `end` its exclusive end, or -1 where no
 * delimiter closes it before `lineEnd`, the line terminator, or the source's end, that ends its
 * content.
 */
interface VerbToken {
  start: number;
  at: number;
  width: number;
  end: number;
  lineEnd: number;
  delimiter: string;
}

/**
 * What follows the token's delimiter, up to its closing delimiter, or to the end of that line where
 * none closes it.
 */
function verbContent(source: string, verb: VerbToken): string {
  const width = /[\ud800-\udbff]/.test(verb.delimiter) ? 2 : verb.width;
  return source.slice(verb.at + width, verb.end < 0 ? verb.lineEnd : verb.end - verb.width);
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
      const verb = { start: index, ...opener, end: -1, lineEnd: line.end };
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

// The list of canonical verb delimiters, in preference order.
const verbDelimiters = "|!+/:;=";

/**
 * Writes every verb's delimiter by pmdoc's CanonicalInlineSource list, cell and open-set rules.
 * A closed verb in a cell is split at each odd-backslash bar in its content.
 */
function respelledVerbs(source: string, cell: boolean): string {
  const verbs: VerbToken[] = [];
  const removed = new Set<number>();
  scanVerbs(source, true, (verb) => {
    verbs.push(verb);
    if (verbLineTerminator.test(verb.delimiter)) {
      removed.add(verb.at);
      if (verb.end >= 0) removed.add(verb.end - verb.width);
    }
  });
  if (verbs.length === 0) return source;
  // Only a terminator that survives respelling ends an unclosed verb's written line.
  const endings: number[] = [];
  for (let at = 0; at < source.length; at++) {
    if (verbLineTerminator.test(source.charAt(at)) && !removed.has(at)) endings.push(at);
  }
  endings.push(source.length);
  let respelled = "";
  let written = 0;
  let line = 0;
  const open = new Set<string>();
  for (const verb of verbs) {
    while (endings[line] < verb.start) {
      open.clear();
      line++;
    }
    let content =
      verb.end < 0
        ? source.slice(
            verb.at + (/[\ud800-\udbff]/.test(verb.delimiter) ? 2 : verb.width),
            endings[line]
          )
        : verbContent(source, verb);
    const closed = verb.end >= 0;
    const oddEnd = (text: string) => backslashesBefore(text, text.length) % 2 === 1;
    const respell =
      !verbDelimiters.includes(verb.delimiter) ||
      open.has(verb.delimiter) ||
      content.includes(verb.delimiter) ||
      (cell && closed && (oddBarIn(content) >= 0 || (verb.delimiter === "|" && oddEnd(content))));
    if (!respell) {
      if (!closed) open.add(verb.delimiter);
      continue;
    }
    respelled += source.slice(written, verb.at);
    written = verb.at + (/[\ud800-\udbff]/.test(verb.delimiter) ? 2 : verb.width);
    if (!closed) {
      const delimiter = freeVerbDelimiter(content, true, open);
      respelled += delimiter;
      open.add(delimiter);
      continue;
    }
    for (let first = true; content !== "" || first; first = false) {
      const split = cell ? oddBarIn(content) : -1;
      const part = content.slice(0, split < 0 ? content.length : split);
      content = content.slice(part.length);
      const barAllowed = !cell || !oddEnd(part);
      const delimiter =
        verbDelimiters.includes(verb.delimiter) &&
        !open.has(verb.delimiter) &&
        !part.includes(verb.delimiter) &&
        (verb.delimiter !== "|" || barAllowed)
          ? verb.delimiter
          : freeVerbDelimiter(part, barAllowed, open);
      respelled += `${first ? "" : source.slice(verb.start, verb.at)}${delimiter}${part}${delimiter}`;
    }
    written = verb.end + (/[\ud800-\udbff]/.test(verb.delimiter) ? 1 : 0);
  }
  return written === 0 ? source : respelled + source.slice(written);
}

/** The offset of the first `|` of `content` that ends an odd run of backslashes, or -1. */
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
 * The first of `verbDelimiters` that `content` does not hold, `|` only where `bar`, or where it
 * holds all of them the first code point from U+00A1 on that is no White_Space and that it does
 * not hold, and in either case none of `taken`.
 */
function freeVerbDelimiter(content: string, bar: boolean, taken?: Set<string>): string {
  const listed = [...verbDelimiters].find(
    (delimiter) =>
      (bar || delimiter !== "|") && !content.includes(delimiter) && !taken?.has(delimiter)
  );
  if (listed !== undefined) return listed;
  const held = new Set(content);
  for (let code = 0xa1; ; code++) {
    const char = String.fromCodePoint(code);
    if (
      !held.has(char) &&
      !taken?.has(char) &&
      !whiteSpace.test(char) &&
      (code < 0xd800 || code > 0xdfff)
    ) {
      return char;
    }
  }
}

/**
 * Chooses an unclosed verb's fallback from its written content, after later verbs and cell bars
 * have their final spelling. Listed delimiters stay; earlier listed open verbs reserve theirs.
 * Reading suffixes backwards visits each content unit once.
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
    const index = verbDelimiters.indexOf(verb.delimiter);
    if (index >= 0) taken |= 1 << index;
    else fallback = true;
  });
  if (!fallback) return source;
  const held = new Set<string>();
  let scanned = source.length;
  let end = -1;
  let changed = false;
  for (let index = verbs.length - 1; index >= 0; index--) {
    const verb = verbs[index];
    if (verb.lineEnd !== end) {
      held.clear();
      end = verb.lineEnd;
      scanned = verb.lineEnd;
    }
    for (const char of source.slice(verb.at + verb.width, scanned)) held.add(char);
    if (!verbDelimiters.includes(verb.delimiter)) {
      let delimiter = "";
      for (let at = 0; at < verbDelimiters.length; at++) {
        const candidate = verbDelimiters.charAt(at);
        if (!held.has(candidate) && (verb.taken & (1 << at)) === 0) {
          delimiter = candidate;
          break;
        }
      }
      if (delimiter === "") {
        for (let code = 0xa1; ; code++) {
          const char = String.fromCodePoint(code);
          if (!held.has(char) && !whiteSpace.test(char) && (code < 0xd800 || code > 0xdfff)) {
            delimiter = char;
            break;
          }
        }
      }
      changed ||= delimiter !== verb.delimiter;
      verb.delimiter = delimiter;
    }
    held.add(verb.delimiter);
    scanned = verb.at;
  }
  if (!changed) return source;
  let result = "";
  let written = 0;
  for (const verb of verbs) {
    result += source.slice(written, verb.at) + verb.delimiter;
    written = verb.at + verb.width;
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
}

/**
 * Locates the dollars the canonical form writes with a backslash before them: outside held text
 * groups each pairs at its brace depth, and inside verb regions each stays a dollar. A held group
 * holds only its own units: where a `}` of a verb region's content closes the group, that region
 * holds each dollar after the group's end as any verb region does. A run of backslashes counts
 * every unit here, a verb region's too, as Markdown's dollar rule reads it: a `$` it reads as
 * escaped needs no backslash, and one it reads bare gets one.
 */
function unescapedDollars(source: string): InlineDollar[] {
  const dollars: InlineDollar[] = [];
  if (!source.includes("$")) return dollars;
  const held = heldTextGroups(source);
  // The verb regions in order, each read once: by the loop where it starts, or by the jump over
  // the held group it starts in.
  const verbs: VerbToken[] = [];
  eachVerb(source, (verb) => {
    if (verb.end >= 0) verbs.push(verb);
  });
  const pending = [-1];
  let backslashes = 0;
  let verbEnd = 0;
  let next = 0;
  for (let index = 0; index < source.length; index++) {
    if (verbs[next]?.start === index) verbEnd = Math.max(verbEnd, verbs[next++].end);
    const char = source.charAt(index);
    if (index < verbEnd) {
      if (char === "$" && backslashes % 2 === 0) dollars.push({ at: index, replacement: "$" });
    } else if (backslashes % 2 === 0) {
      const end = held?.get(index);
      if (end !== undefined) {
        for (; next < verbs.length && verbs[next].start < end; next++) {
          verbEnd = Math.max(verbEnd, verbs[next].end);
        }
        index = end - 1;
        backslashes = 0;
        continue;
      }
      if (char === "$") {
        dollars.push({ at: index, replacement: "$" });
        const depth = pending.length - 1;
        const open = pending[depth];
        if (open >= 0) {
          dollars[open].replacement = "(";
          dollars[dollars.length - 1].replacement = ")";
          pending[depth] = -1;
        } else {
          pending[depth] = dollars.length - 1;
        }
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
 * `source` without edge whitespace and an ending backslash that escapes nothing, until neither,
 * with an ending control space written `\space`: `x \` is `x`, and `x\ ` is `x\space`. The last
 * verb region keeps all its units, none of which is part of the ending run of backslashes.
 */
function trimInlineSource(source: string): string {
  let start = 0;
  while (start < source.length && whiteSpace.test(source.charAt(start))) start++;
  const kept = source.slice(start);
  let verbEnd = 0;
  for (const end of verbRegions(kept)?.values() ?? []) verbEnd = Math.max(verbEnd, end);
  let rest = kept.length;
  for (;;) {
    let end = rest;
    while (end > verbEnd && whiteSpace.test(kept.charAt(end - 1))) end--;
    let run = 0;
    while (end - run > verbEnd && kept.charCodeAt(end - run - 1) === 92) run++;
    if (run % 2 === 0) return kept.slice(0, end);
    if (end < rest && " \t\n\r".includes(kept.charAt(end))) return `${kept.slice(0, end)}space`;
    rest = end - 1;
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
 * Writes each soft break of a textblock holding a formula whose canonical source holds `\text{` as
 * the space it draws as, as pmdoc's writer writes every soft break, without changing the live
 * document. Only such a formula opens a group the boundary scan holds (writeMathBoundaries), and a
 * soft break written as a line ending would end the scan's line where pmdoc's scan reads it on.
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
  depth?: number;
}

interface BoundaryOpen {
  formula?: MathWriteNode;
  at: number;
  held: boolean;
  first: number;
  last: number;
}

interface BoundaryBrace {
  node: MathWriteNode;
  at: number;
  next: number;
  escaped: boolean;
}

// Only serializer-owned image nodes enter this map. The default image writer keeps its own
// escaping; its label's safe() call adds these context-dependent escapes without changing alt.
const escapedImageAltBraces = new WeakMap<object, Set<number>>();

function hasTextGroupCandidate(node: MathWriteNode): boolean {
  if (node.type === "math_inline") return node.value?.includes("\\text") === true;
  for (const child of node.children ?? []) {
    if (hasTextGroupCandidate(child)) return true;
  }
  return false;
}

/**
 * Writes only the serializer's mdast, never the live document. Each textblock gets one scan,
 * through its marks, and each table cell a separate scan. This is pmdoc's formulaBoundaries:
 * prose braces can be escaped; a brace in another node's bytes instead spaces the earlier
 * incomplete `\text{`. Complete groups use exactly heldTextGroups' brace rule.
 */
function writeMathBoundaries(root: MathWriteNode): void {
  function walk(node: MathWriteNode, cell: boolean): void {
    cell ||= node.type === "tableCell";
    if (node.type === "paragraph" || node.type === "heading" || node.type === "tableCell") {
      if (!hasTextGroupCandidate(node)) return;
      const lineBreaks = !cell && (node.type !== "heading" || (node.depth ?? 1) <= 2);
      const scan = new MathBoundaryScan(cell, lineBreaks);
      scan.walk(node);
      scan.finish(node);
    } else {
      for (const child of node.children ?? []) walk(child, cell);
    }
  }
  walk(root, false);
}

class MathBoundaryScan {
  private readonly stack: BoundaryOpen[] = [];
  private readonly braces: BoundaryBrace[] = [];
  private readonly spaced = new Map<MathWriteNode, number[]>();
  private reading = false;

  constructor(
    private readonly cell: boolean,
    private readonly lineBreaks: boolean
  ) {}

  walk(node: MathWriteNode, next?: MathWriteNode): void {
    switch (node.type) {
      case "math_inline":
        this.formula(node);
        return;
      case "text":
        this.bytes(node.value ?? "", node, next?.type === "html");
        return;
      case "inlineCode":
      case "html":
        this.bytes(node.value ?? "");
        return;
      case "break":
        // The writer writes a line ending right before raw HTML as a space, so that the HTML stays
        // inline (mdast-util-to-markdown's containerPhrasing): the written line goes on there.
        if (this.lineBreaks && next?.type !== "html") this.endLine();
        return;
      case "image":
        this.bytes(node.alt ?? "", node);
        this.bytes(`](${node.url ?? ""} "${node.title ?? ""}")`);
        return;
      case "footnoteReference":
        this.bytes(`[^${node.identifier ?? ""}]`);
        return;
      case "link": {
        const text = node.children?.length === 1 ? node.children[0] : undefined;
        const value = text?.type === "text" ? text.value : undefined;
        const url = node.url ?? "";
        // The writer writes the link as an autolink where mdast-util-to-markdown 2.1.2's
        // formatLinkAsAutolink (lib/util/format-link-as-autolink.js) does; its scheme and
        // character tests are that file's own.
        const autolink =
          !node.title &&
          value !== undefined &&
          (value === url || `mailto:${value}` === url) &&
          /^[a-z][a-z+.-]+:/i.test(url) &&
          !/[\0- <>\u007F]/.test(url);
        if (autolink) {
          this.bytes(`<${url}>`);
          return;
        }
        this.children(node);
        this.bytes(`](${url} "${node.title ?? ""}")`);
        return;
      }
      default:
        this.children(node);
    }
  }

  private children(node: MathWriteNode): void {
    const children = node.children ?? [];
    for (const [index, child] of children.entries()) this.walk(child, children[index + 1]);
  }

  /**
   * Reads the bytes of `value`. `beforeHtml` is whether raw HTML follows it: a line ending that
   * ends `value` is then written as a space, as a break is there.
   */
  private bytes(value: string, text?: MathWriteNode, beforeHtml = false): void {
    let start = 0;
    for (;;) {
      let newline = this.lineBreaks ? value.indexOf("\n", start) : -1;
      if (beforeHtml && newline === value.length - 1) newline = -1;
      const end = newline < 0 ? value.length : newline;
      if (this.reading) {
        textGroupBraces(value.slice(start, end), false, (at, code) => {
          if (code === 123) this.stack.push({ at: -1, held: false, first: -1, last: -1 });
          else this.close(text, start + at);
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
      if (code === 123) {
        this.stack.push({ formula: node, at, held: false, first: -1, last: -1 });
        own++;
      } else if (own > 0) {
        this.stack.pop();
        own--;
      } else {
        this.close();
      }
    });
    for (let top = this.stack.length - own; top < this.stack.length; top++) {
      const opener = this.stack[top];
      opener.held =
        opensTextGroup(source, opener.at) && backslashesBefore(source, opener.at - 5) % 2 === 0;
    }
  }

  private close(node?: MathWriteNode, at = 0): void {
    const opener = this.stack[this.stack.length - 1];
    if (opener === undefined) return;
    if (!opener.held) {
      this.stack.pop();
      return;
    }
    if (node !== undefined) {
      const index = this.braces.length;
      this.braces.push({ node, at, next: -1, escaped: false });
      if (opener.first < 0) opener.first = index;
      else this.braces[opener.last].next = index;
      opener.last = index;
      return;
    }
    // A later unescapable brace forces the opener apart. Its first kept prose brace now
    // closes it, and the remaining list and trigger are read against the openers below.
    let first = -1;
    while (this.stack.length > 0) {
      const open = this.stack.pop() as BoundaryOpen;
      if (open.held) {
        if (open.first >= 0) {
          if (first >= 0) this.braces[open.last].next = first;
          first = open.first;
        }
        const formula = open.formula as MathWriteNode;
        let offsets = this.spaced.get(formula);
        if (offsets === undefined) {
          offsets = [];
          this.spaced.set(formula, offsets);
        }
        offsets.push(open.at);
      }
      if (first < 0) return;
      first = this.braces[first].next;
    }
  }

  private endLine(): void {
    for (const opener of this.stack) {
      for (let brace = opener.first; brace >= 0; brace = this.braces[brace].next)
        this.braces[brace].escaped = true;
    }
    this.stack.length = 0;
    this.reading = false;
  }

  finish(root: MathWriteNode): void {
    this.endLine();
    for (const [formula, offsets] of this.spaced) {
      const source = formula.value ?? "";
      const parts: string[] = [];
      let written = 0;
      for (const at of offsets.reverse()) {
        parts.push(source.slice(written, at), " ");
        written = at;
      }
      parts.push(source.slice(written));
      formula.value = parts.join("");
    }
    const escapes = new Map<MathWriteNode, number[]>();
    for (const brace of this.braces) {
      if (!brace.escaped) continue;
      if (brace.node.type === "image") {
        let offsets = escapedImageAltBraces.get(brace.node);
        if (offsets === undefined) {
          offsets = new Set();
          escapedImageAltBraces.set(brace.node, offsets);
        }
        offsets.add(brace.at);
        continue;
      }
      let offsets = escapes.get(brace.node);
      if (offsets === undefined) {
        offsets = [];
        escapes.set(brace.node, offsets);
      }
      offsets.push(brace.at);
    }
    function split(parent: MathWriteNode): void {
      let children: MathWriteNode[] | undefined;
      for (const [index, child] of (parent.children ?? []).entries()) {
        const offsets = escapes.get(child);
        if (offsets === undefined) {
          split(child);
          children?.push(child);
          continue;
        }
        children ??= parent.children?.slice(0, index) ?? [];
        const value = child.value ?? "";
        let written = 0;
        for (const at of offsets) {
          if (at > written) children.push({ type: "text", value: value.slice(written, at) });
          children.push({ type: "dispatchMathBrace", value: "}" });
          written = at + 1;
        }
        if (written < value.length) children.push({ type: "text", value: value.slice(written) });
      }
      if (children !== undefined) parent.children = children;
    }
    if (escapes.size > 0) split(root);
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
// where the try from it fails (`closingDollar`), the `$` is text, and a later `$` may open.
const inline: Tokenizer = function (effects, ok, nok) {
  // A `$` written as a backslash escape is text, as one written as a character reference is, and
  // keeps no following `$` from opening a formula, as Pandoc reads it: `a\$$y$` is the text `a$`
  // and the formula `y`. Only a `$` written bare keeps it from opening.
  const last = this.events[this.events.length - 1];
  if (this.previous === 36 && !(last?.[0] === "exit" && last[1].type === "characterEscape"))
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
  data.toMarkdownExtensions ??= [];
  data.toMarkdownExtensions.push({
    handlers: {
      root: (node, _parent, state, info) => {
        const writeImage = state.handlers.image;
        state.handlers.image = Object.assign(
          (...args: Parameters<typeof writeImage>) => {
            const [image, parent, imageState, imageInfo] = args;
            const offsets = escapedImageAltBraces.get(image);
            if (offsets === undefined) return writeImage(image, parent, imageState, imageInfo);
            const safe = imageState.safe;
            imageState.safe = (value, config) => {
              const written = safe.call(imageState, value, config);
              if (imageState.stack[imageState.stack.length - 1] !== "label") return written;
              const parts: string[] = [];
              let sourceAt = -1;
              let from = 0;
              for (let at = 0; at < written.length; at++) {
                if (written.charAt(at) !== "}") continue;
                sourceAt = (value ?? "").indexOf("}", sourceAt + 1);
                if (!offsets.has(sourceAt)) continue;
                parts.push(written.slice(from, at), "\\");
                from = at;
              }
              if (parts.length === 0) return written;
              parts.push(written.slice(from));
              return parts.join("");
            };
            try {
              return writeImage(image, parent, imageState, imageInfo);
            } finally {
              imageState.safe = safe;
            }
          },
          { peek: () => "!" }
        );
        writeMathBoundaries(node as unknown as MathWriteNode);
        return state.containerFlow(node, info);
      },
      dispatchMathBrace: Object.assign(() => "\\}", { peek: () => "\\" }),
      math_inline: (node, _parent, state) => {
        // The canonical source reads back as itself; the live editor keeps the source as typed.
        const cell = state.stack.includes("tableCell");
        const value = canonicalInlineSource((node as MathLiteral).value ?? "", cell);
        return value === "" ? "" : `$${cell ? escapeCellPipes(value) : value}$`;
      },
      math_block: (node) => {
        const value = (node as MathLiteral).value ?? "";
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
