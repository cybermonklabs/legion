/**
 * The Markdown writers' handlers for text and for the three marks written as a delimiter run
 * around their words: strong (`**`), emphasis (`*`) and strikethrough (`~~`).
 *
 * A delimiter run opens or closes a mark only where CommonMark's flanking rules let it, and that
 * turns on the characters on either side of it: `see a**!Zed** here` opens no strong, because
 * its `**` stands between a letter and punctuation, and `** text**` opens none where the words
 * start with a tab (U+0009), a no-break space (U+00A0), an ideographic space (U+3000) or a
 * byte-order mark (U+FEFF), which the browser editor's engine takes for whitespace. So a
 * character beside a run that would keep it from opening or closing is written as a character
 * reference, which the flanking rules read as punctuation (`see &#x61;**!Zed** here`,
 * `**&#xA0;text**`), by the rule of mdast-util-to-markdown's own strong and emphasis handlers
 * (`encodeInfo`). mdast-util-to-markdown's text handler writes a space a reader trims, at the
 * start of a paragraph or the end of one, as `&#x20;`.
 *
 * The two readers of the writers' Markdown classify a character beside a run apart. The engine,
 * micromark, classifies UTF-16 code units, so a character outside the Basic Multilingual Plane is
 * a surrogate half to it, neither whitespace nor punctuation; goldmark, Go's reader, classifies
 * whole characters, so a symbol there such as U+1F600 is punctuation to it, and it takes a
 * byte-order mark for a letter. `encodeInfo` asks the engine's classification alone, by which
 * `see a**😀Zed** here` needs no reference, though goldmark reads its `**`, between a letter and
 * punctuation, as literal delimiters. The handlers here ask both: a character is written as a
 * reference where either classification asks for one (`encodeSides`). A reference is punctuation
 * to both readers, so one written for either keeps the run opening and closing for the other.
 *
 * `@milkdown/core` registers text, strong and emphasis handlers of its own in the live editor's
 * `remarkStringifyOptionsCtx`, which do none of this: its text handler writes a text that ends in
 * whitespace as it is, and its strong and emphasis handlers put the run beside whatever stands
 * there, so each of the shapes above would read back without the mark, or without the spaces.
 * `attentionHandlers`, which both writers install, holds mdast-util-to-markdown's own text
 * handler, which the headless engine's writer has already and the live editor's takes in place of
 * Milkdown's, and this module's mark handlers. mdast-util-gfm-strikethrough's handler writes `~~`
 * with no rule at all, beside a no-break space too; GFM's tildes open and close by the same
 * flanking rules as an asterisk, so this module's strikethrough handler is its strong handler with
 * `~~`.
 *
 * A line ending beside a run stays as it is. Where the words start or end with whitespace, the
 * rule writes the character outside the run as a reference too, but a line ending there needs
 * none: it is whitespace to the flanking rules, beside which the run opens and closes once the
 * whitespace inside is a reference. And a reference there would end the hard break: after its
 * backslash, `\&#xA;` reads as an escaped `&` and the text `#xA;`, so the break is lost. So
 * `encodeSides` never writes a line ending outside a run as a reference.
 *
 * Nor is a character written as a reference that a reader decodes as U+FFFD: both readers decode
 * a numeric reference to a C0 control other than a tab, a line ending or a form feed, to a C1
 * control or to a noncharacter as U+FFFD (micromark-util-decode-numeric-character-reference), so
 * such a reference would change the text, where the character as it is changes at most the mark.
 * Where the character inside a run is one, the run cannot open or close there whatever stands
 * outside, so neither side is written as a reference.
 *
 * Milkdown's strong and emphasis marks hold the marker they were typed or read with, `*` or `_`,
 * and `@milkdown/core`'s handlers write each mark with its own. Both writers' handlers here do too
 * (`heldMarker`), so touching marks of one kind held with different markers are written
 * `__Zed__**More**`, which reads back, where one marker for both would write `**Zed****More**`.
 *
 * Two runs of `*` that touch, the closing run of one strong or emphasis and the opening run of the
 * next, are one run to the readers, as in `**Zed***More*`, and that one run must close the first
 * mark and open the second. By CommonMark's flanking rules it can do both only between two letters
 * or two punctuation characters: `**Zed***!More*` closes the strong and opens nothing, so the
 * emphasis is lost. Both readers also let it close right after a `*`, `_` or `~`, written as it is
 * or escaped, as in `**a\~***More*`. The two characters that decide it stand beyond the whole
 * joined run: a strong or emphasis written with `*` nested at either edge adds its own run to it,
 * as in `***Mid*****!**`, a strong over `Mid` and `!` with an emphasis over `Mid` alone, which the
 * writer writes as two strongs, the first inside the emphasis; and a strikethrough, code, link or
 * HTML at an edge is written with punctuation there. Whitespace right inside a run is written as a
 * reference, which is punctuation. Where the joined run does not turn from the one mark to the
 * other for both readers, each of the two characters that is not punctuation to both is written as
 * a reference, punctuation to both, save a line ending and a character whose reference decodes as
 * U+FFFD (`turnJoinedRun`): `**Ze&#x64;***!More*`, `**Zed!***&#x4D;ore*`.
 *
 * A run of `_` opens and closes by a stricter rule than `*` (`underscoreForms`): never between two
 * letters, and a `_` beside it joins it, so `a_b_c` and `__Zed___More_` read as text. So a mark
 * held with `_` whose runs cannot open or close where they stand is written with `*`, save where
 * a strong or emphasis written with `*` touches it, of either kind (`touchesStarredMark`). With `*`
 * the two marks' runs would join into one, which between marks of one kind cannot turn at all
 * (`*Zed**More*` reads as one emphasis over `Zed**More`, by CommonMark's rule of three) and
 * between marks of two kinds turns only where the characters beside it let it (`*Zed***!More**x`
 * loses the strong). Kept with `_`, the mark's run stands beside the other's run of `*`,
 * punctuation, after which a run of `_` opens and before which it closes, and each character on
 * its other side that keeps a run of `_` from opening or closing is written as a reference, by
 * `encodeInfo`'s rule for `_` (`sidesUnder`), as in `*Zed*__!More__&#x78;`. A text that ends in
 * `*` is no such mark: its `*` is written escaped, so the run after it stands alone and reads back,
 * as `a\**b*c` does.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";
import { decodeNumericCharacterReference } from "micromark-util-decode-numeric-character-reference";
import { indexIn, type Parent, type Phrasing } from "./hard-break-before-html.js";

declare module "mdast-util-to-markdown" {
  interface ConstructNameMap {
    /** A strikethrough's words, the construct mdast-util-gfm-strikethrough's handler enters and
     *  its unsafe pattern for `~` names, which that package's own declarations add. */
    strikethrough: "strikethrough";
  }
}

/** A strong or emphasis node, the two marks whose run may be `*`. */
type StrongOrEmphasis = Extract<Phrasing, { type: "strong" | "emphasis" }>;

/** Which of the two characters beside a delimiter run are written as references. */
interface EncodeSides {
  readonly inside: boolean;
  readonly outside: boolean;
}

const NEITHER: EncodeSides = { inside: false, outside: false };
const INSIDE: EncodeSides = { inside: true, outside: false };
const OUTSIDE: EncodeSides = { inside: false, outside: true };
const BOTH: EncodeSides = { inside: true, outside: true };

/** What the flanking rules take a character beside a delimiter run for. */
type Kind = "whitespace" | "punctuation" | "other";

/** How the browser editor's engine sees the character `code` beside a delimiter run, as
 *  `classifyCharacter` (micromark-util-classify-character), which `encodeInfo` calls too, sorts
 *  it. The engine reads code units, so it sees one half of a character outside the Basic
 *  Multilingual Plane, which is neither whitespace nor punctuation. */
function engineKind(code: number): Kind {
  if (code > 0xffff) return "other";
  if (markdownLineEndingOrSpace(code) || unicodeWhitespace(code)) return "whitespace";
  return unicodePunctuation(code) ? "punctuation" : "other";
}

/** micromark-util-character's test for `unicodePunctuation`, which takes one code unit, for a
 *  whole character. */
const PUNCTUATION_OR_SYMBOL = /\p{P}|\p{S}/u;

/** How goldmark sees the character `code` beside a delimiter run. It reads whole characters, so
 *  one outside the Basic Multilingual Plane is punctuation where it is Unicode punctuation or a
 *  symbol (`util.IsPunctRune`), as U+1F600 is, and a letter otherwise. A byte-order mark is no
 *  space to it (`util.IsSpaceRune`), so a letter. Any other character the rule takes as the
 *  engine does, U+0085 among them, though goldmark takes it for whitespace: its numeric
 *  reference decodes as U+FFFD in both readers, so writing it as one would change the text. */
function goldmarkKind(code: number): Kind {
  if (code > 0xffff) {
    return PUNCTUATION_OR_SYMBOL.test(String.fromCodePoint(code)) ? "punctuation" : "other";
  }
  return code === 0xfeff ? "other" : engineKind(code);
}

/** Whether both readers take the character `code` for punctuation. */
function punctuationToBoth(code: number): boolean {
  return engineKind(code) === "punctuation" && goldmarkKind(code) === "punctuation";
}

/**
 * Which characters beside a run of `marker`, as one reader classifies them, keep it from opening
 * or closing, and are written as references: the rule of mdast-util-to-markdown's `encodeInfo`
 * (`lib/util/encode-info.js`), which the package does not export.
 *
 * - Whitespace inside keeps any run from forming: it is written as a reference, and so is a
 *   letter or whitespace outside, which would then stand beside punctuation.
 * - Punctuation inside forms only with whitespace or punctuation outside, so a letter outside is
 *   written as a reference.
 * - A letter inside forms whatever stands outside a run of `*` or `~`, but a run of `_` between
 *   two letters neither opens nor closes, so for `_` a letter outside is written as a reference.
 *   `encodeInfo` writes the letter inside as one too; the one outside is enough, since a
 *   reference is punctuation to both readers, and a run of `_` opens after punctuation and closes
 *   before it.
 */
function sidesUnder(outside: Kind, inside: Kind, marker: string): EncodeSides {
  if (inside === "whitespace") return outside === "punctuation" ? INSIDE : BOTH;
  if (outside !== "other") return NEITHER;
  return inside === "punctuation" || marker === "_" ? OUTSIDE : NEITHER;
}

/** Which of `outside` and `inside`, the characters on either side of a run of `marker`, are
 *  written as references: each side the engine's classification or goldmark's asks for
 *  (`sidesUnder`), save a character inside whose reference a reader decodes as U+FFFD
 *  (`decodesAsReplacement`), and save a character outside that stays as it is (`staysAsItIs`): a
 *  line ending, beside which the run forms as it is, or one whose reference decodes as U+FFFD. */
function encodeSides(outside: number, inside: number, marker: string): EncodeSides {
  const engine = sidesUnder(engineKind(outside), engineKind(inside), marker);
  const goldmark = sidesUnder(goldmarkKind(outside), goldmarkKind(inside), marker);
  const encodeInside = engine.inside || goldmark.inside;
  if (encodeInside && decodesAsReplacement(inside)) return NEITHER;
  return {
    inside: encodeInside,
    outside: (engine.outside || goldmark.outside) && !staysAsItIs(outside),
  };
}

/** Whether the readers decode the numeric character reference to `code` as U+FFFD, `code` itself
 *  being no U+FFFD. NaN, which stands for no character, is not, and neither is a half of a
 *  surrogate pair: the phrasing hands a mark only the last code unit of the text before it, and a
 *  half written as a reference is joined with its other half into the whole character's
 *  reference, or into the character itself where the readers decode that reference as U+FFFD
 *  (./whole-character-references.ts). */
export function decodesAsReplacement(code: number): boolean {
  return (
    !Number.isNaN(code) &&
    code !== 0xfffd &&
    (code < 0xd800 || code > 0xdfff) &&
    decodeNumericCharacterReference(code.toString(16), 16) === "\uFFFD"
  );
}

/** Whether the character `code` beside a run stays as it is where a rule would write it as a
 *  reference: a line feed or a carriage return, whose reference would end a hard break (after its
 *  backslash, `\&#xA;` reads as an escaped `&`), and a character whose reference the readers
 *  decode as U+FFFD (`decodesAsReplacement`). The line feed and carriage return are tested as code
 *  points: micromark-util-character's `markdownLineEnding` takes micromark's own codes for them. */
function staysAsItIs(code: number): boolean {
  return code === 10 || code === 13 || decodesAsReplacement(code);
}

/** The character of `text` that ends right before its code unit `at`, NaN where there is none:
 *  the whole character where a surrogate pair ends there. */
function codePointBefore(text: string, at: number): number {
  const pair = text.codePointAt(at - 2) ?? 0;
  return pair > 0xffff ? pair : text.charCodeAt(at - 1);
}

/** The last character of `text`, NaN where it is empty: the whole character where `text` ends
 *  in a surrogate pair. */
function lastCodePoint(text: string): number {
  return codePointBefore(text, text.length);
}

/** `code` as the hexadecimal character reference mdast-util-to-markdown writes. */
export function characterReference(code: number): string {
  return `&#x${code.toString(16).toUpperCase()};`;
}

/** A mark written as a delimiter run. */
interface DelimiterRun {
  /** The construct its words are written in, which the writer's unsafe patterns name. */
  readonly construct: "strong" | "emphasis" | "strikethrough";
  /** How many markers one run is. */
  readonly length: number;
  /** The marker the writer prefers for the mark, which the phrasing before the mark peeks at
   *  too. */
  readonly marker: Handle;
}

/** Whether a run of `_` between `outside` and `inside`, the characters on either side of it, opens
 *  or closes where it stands, as both readers classify the two characters: `encodeInfo`'s rule for
 *  `_` (`sidesUnder`) writes neither as a reference. That rule writes the letter outside a run of
 *  `_` with a letter inside as one, so the run forms never between two letters. A paragraph's
 *  edge (NaN) is whitespace to the rule. A `_` on either side joins the run into a longer one, so
 *  the run stands beside none. */
function underscoreForms(outside: number, inside: number): boolean {
  if (outside === 0x5f || inside === 0x5f) return false;
  const kind = (code: number, kindOf: (code: number) => Kind): Kind =>
    Number.isNaN(code) ? "whitespace" : kindOf(code);
  return [engineKind, goldmarkKind].every(
    (kindOf) => sidesUnder(kind(outside, kindOf), kind(inside, kindOf), "_") === NEITHER
  );
}

/** Whether `node` is a strong or an emphasis. */
function isStrongOrEmphasis(node: Phrasing | undefined): node is StrongOrEmphasis {
  return node?.type === "strong" || node?.type === "emphasis";
}

/** Whether `node`, a strong or emphasis that `parent` holds, holds the marker `*` (`heldMarker`),
 *  with which it is written. */
function heldWithStar(node: StrongOrEmphasis, parent: Parent, state: State, info: Info): boolean {
  return HELD_MARKER[node.type](node, parent, state, info) === "*";
}

/** The child right before `parent`'s child at `index` where it is a strong or emphasis whose
 *  writing, which `info.before` ends, ends in a run of `*`, as one held with `_` does where it was
 *  written with `*`; else undefined. */
function starredBefore(parent: Parent, index: number, info: Info): StrongOrEmphasis | undefined {
  const prior = parent.children[index - 1];
  return isStrongOrEmphasis(prior) && info.before.endsWith("*") ? prior : undefined;
}

/** The child right after `parent`'s child at `index` where it is a strong or emphasis held with
 *  `*`, which is written so (`heldWithStar`); else undefined. */
function starredAfter(
  parent: Parent,
  index: number,
  state: State,
  info: Info
): StrongOrEmphasis | undefined {
  const next = parent.children[index + 1];
  return isStrongOrEmphasis(next) && heldWithStar(next, parent, state, info) ? next : undefined;
}

/** Whether a strong or emphasis written with `*` touches `parent`'s child at `index`: right before
 *  it (`starredBefore`) or right after it (`starredAfter`). */
function touchesStarredMark(parent: Parent, index: number, state: State, info: Info): boolean {
  return (
    starredBefore(parent, index, info) !== undefined ||
    starredAfter(parent, index, state, info) !== undefined
  );
}

/** An edge of a mark's words: its start, where its opening run stands, or its end. */
type Edge = "start" | "end";

/** The child at the `edge` of `node`'s words, undefined where `node` has none. */
function edgeChild(node: StrongOrEmphasis, edge: Edge): Phrasing | undefined {
  return node.children[edge === "start" ? 0 : node.children.length - 1];
}

/** Stands for the edge of a node other than text, strong, emphasis and strikethrough, which is
 *  written with punctuation there: a code span's backtick, a link's or an image's brackets,
 *  parentheses and angle brackets, inline HTML's angle brackets, a span mark's tags. */
const PUNCTUATION_EDGE = 0x21;

/**
 * The character beyond a run of `*` at the `edge` of `node`'s words, `node` being written with
 * `*`, as the tree holds it: `~` where a strikethrough stands there, PUNCTUATION_EDGE where another
 * node written with punctuation does. A strong or emphasis held with `*` nested at that edge adds
 * its own run of `*` to the run, so the character is the one beyond its run in turn. Undefined
 * where the tree does not tell the character as it is written: beyond a strong or emphasis held
 * with `_` nested there, which is written with `_` or `*` by its own surroundings; in an empty
 * mark; and in a text of one character other than punctuation to both readers, which the phrasing
 * may write as a reference for a mark on its other side, a neighbour's request
 * (`attentionEncodeSurroundingInfo`) or a joined run's (`turnJoinedRun`). Neither writes such
 * punctuation as a reference.
 */
function beyondRun(
  node: StrongOrEmphasis,
  edge: Edge,
  state: State,
  info: Info
): number | undefined {
  const child = edgeChild(node, edge);
  if (child === undefined) return undefined;
  if (isStrongOrEmphasis(child)) {
    return heldWithStar(child, node, state, info) ? beyondRun(child, edge, state, info) : undefined;
  }
  if (child.type === "delete") return 0x7e;
  if (child.type !== "text") return PUNCTUATION_EDGE;
  const { value } = child;
  const code = edge === "start" ? (value.codePointAt(0) ?? Number.NaN) : lastCodePoint(value);
  return value.length > (code > 0xffff ? 2 : 1) || punctuationToBoth(code) ? code : undefined;
}

/** How one reader takes the character `code` right inside a run of `*`: whitespace there is
 *  written as a reference (`encodeSides`), which is punctuation, save where its reference decodes
 *  as U+FFFD. */
function kindInsideRun(code: number, kindOf: (code: number) => Kind): Kind {
  return encodeSides(0x2a, code, "*").inside ? "punctuation" : kindOf(code);
}

/** Whether the run of `*` that joins the closing run of one mark to the opening run of the next,
 *  between `left` and `right`, the characters beyond it, closes the one and opens the other for
 *  both readers: by CommonMark's flanking rules a run of `*` can both close and open only between
 *  two letters or two punctuation characters, and beside a letter and punctuation it does only
 *  one. */
function joinedRunTurns(left: number, right: number): boolean {
  return [engineKind, goldmarkKind].every((kindOf) => {
    const kind = kindInsideRun(left, kindOf);
    return kind !== "whitespace" && kind === kindInsideRun(right, kindOf);
  });
}

/** How many code units at the `edge` of `words`, `node`'s words as written, are the runs of `*` of
 *  the strong and emphasis marks nested at that edge, each written with `*`, past the first
 *  `depth`. */
function nestedStarRuns(node: StrongOrEmphasis, words: string, edge: Edge, depth = 0): number {
  const child = edgeChild(node, edge);
  if (!isStrongOrEmphasis(child)) return depth;
  const run = child.type === "strong" ? "**" : "*";
  const from = edge === "start" ? depth : words.length - depth - run.length;
  return from >= 0 && words.startsWith(run, from)
    ? nestedStarRuns(child, words, edge, depth + run.length)
    : depth;
}

/**
 * `words`, the words of one of `first` and `second` as written, two touching strong or emphasis
 * marks written with `*`, with the character beyond their joined run at its `edge` written as a
 * reference where the run does not close `first` and open `second` for both readers
 * (`joinedRunTurns`) and the character is not punctuation to both: `first`'s words at their end,
 * `second`'s at their start. A reference is punctuation to both readers, and the run turns between
 * two punctuation characters. A line ending stays as it is, and so does a character whose reference
 * decodes as U+FFFD (`staysAsItIs`).
 *
 * Both marks' handlers judge the run from the same two characters of the tree (`beyondRun`), so
 * they agree whether it turns, and each writes its own side. Where the tree does not tell one of
 * the two, both write their own as a reference where it is not punctuation, which turns the run
 * whatever the other is. Right after a `*`, `_` or `~`, as it is or escaped, both readers let the
 * run close (micromark's attention markers, which Go's reader follows), and it opens before any
 * character but whitespace, which right inside a run is a reference already: there it turns
 * whatever follows.
 */
function turnJoinedRun(
  first: StrongOrEmphasis,
  second: StrongOrEmphasis,
  words: string,
  edge: Edge,
  state: State,
  info: Info
): string {
  const left = beyondRun(first, "end", state, info);
  if (left === 0x2a || left === 0x5f || left === 0x7e) return words;
  const right = beyondRun(second, "start", state, info);
  if (left !== undefined && right !== undefined && joinedRunTurns(left, right)) return words;
  const depth = nestedStarRuns(edge === "start" ? second : first, words, edge);
  const at = edge === "start" ? depth : words.length - depth;
  const code =
    edge === "start" ? (words.codePointAt(at) ?? Number.NaN) : codePointBefore(words, at);
  if (Number.isNaN(code) || staysAsItIs(code) || punctuationToBoth(code)) return words;
  const width = code > 0xffff ? 2 : 1;
  const from = edge === "start" ? at : at - width;
  return words.slice(0, from) + characterReference(code) + words.slice(from + width);
}

/**
 * The handler of a mark written as a delimiter run, as mdast-util-to-markdown's strong and
 * emphasis handlers (`lib/handle/strong.js`, `lib/handle/emphasis.js`) write it: the run, the
 * words through the writer's own phrasing, and the run again.
 *
 * A mark whose marker is `_` is written so where both of its runs can open and close as they
 * stand (`underscoreForms`). Otherwise it is written with `*`, which opens and closes beside more
 * characters, save where a strong or emphasis written with `*` touches it, of either kind
 * (`touchesStarredMark`): there it keeps `_`, so that its run does not join the other's run of
 * `*` into one, which may close the one mark and open the other for neither reader, and stands
 * beside punctuation, the other's run, instead.
 *
 * A run of `*` or `~`, and a run of `_` that touches such a mark, has `encodeSides` for its marker
 * at both runs. A character inside a run that keeps it from forming is written as a reference
 * here, the whole character's where it is outside the Basic Multilingual Plane. One outside it is
 * written so by the phrasing around the mark, which reads `attentionEncodeSurroundingInfo` and
 * writes a half of a surrogate pair there, which the writer then joins into the whole character's
 * reference, or into the character itself where that reference decodes as U+FFFD
 * (./whole-character-references.ts).
 *
 * Where a strong or emphasis written with `*` touches this mark, written with `*` too, their two
 * runs are one, which must close the first and open the second for both readers, and turns only
 * between two letters or two punctuation characters (`joinedRunTurns`), or right after a `*`, `_`
 * or `~` (`turnJoinedRun`): each of the two handlers writes the character on its own side of that
 * run as a reference where the run does not turn and the character is not punctuation to both
 * readers, the first at its closing run and the second at its opening run. A strong or emphasis
 * whose held marker is `*` is written so, and one held with `_` beside it keeps `_`, so the next
 * sibling is written with `*` where it is held with `*`.
 */
function attentionHandler({ construct, length, marker }: DelimiterRun): Handle & { peek: Handle } {
  /** The mark written with `char`: its opening run, its words and its closing run. */
  const written = (
    node: Parameters<Handle>[0],
    state: State,
    info: Info,
    char: string
  ): [string, string, string] => {
    const run = char.repeat(length);
    const exit = state.enter(construct);
    const tracker = state.createTracker(info);
    const before = tracker.move(run);
    const between = tracker.move(
      state.containerPhrasing(node, { ...tracker.current(), after: char, before })
    );
    const after = tracker.move(run);
    exit();
    return [before, between, after];
  };
  const handle = (
    node: Parameters<Handle>[0],
    parent: Parameters<Handle>[1],
    state: State,
    info: Info
  ): string => {
    const outsideBefore = lastCodePoint(info.before);
    const outsideAfter = info.after.codePointAt(0) ?? Number.NaN;
    const index = parent === undefined ? -1 : indexIn(parent, node, state);
    let char = marker(node, parent, state, info);
    let runs = written(node, state, info, char);
    if (runs[1] === "") {
      // A mark over no words, as Milkdown's writer leaves a mark over spaces alone once it moves
      // the spaces at a mark's edges out of it, is written as nothing: its runs alone would read as
      // literal delimiters. The phrasing then hands the sibling after it no character before it, so
      // where this mark opens a line it asks for that sibling's leading space or tab to be written
      // as a reference, as the text handler writes one that a reader trims at a line's start.
      const opensLine = info.before === "" || /[\n\r]$/.test(info.before);
      state.attentionEncodeSurroundingInfo = {
        after: opensLine && (info.after === " " || info.after === "\t"),
        before: false,
      };
      return "";
    }
    if (char === "_") {
      const words = runs[1];
      if (
        underscoreForms(outsideBefore, words.codePointAt(0) ?? Number.NaN) &&
        underscoreForms(outsideAfter, lastCodePoint(words))
      ) {
        state.attentionEncodeSurroundingInfo = { after: false, before: false };
        return runs.join("");
      }
      if (parent === undefined || index < 0 || !touchesStarredMark(parent, index, state, info)) {
        char = "*";
        runs = written(node, state, info, char);
      }
    }
    let [before, between, after] = runs;
    // A joined run's reference goes first: where it is the words' only character, it stands at
    // the other run too, which the rule below then judges beside it.
    if (char === "*" && parent !== undefined && index >= 0) {
      const prior = starredBefore(parent, index, info);
      if (prior !== undefined) between = turnJoinedRun(prior, node, between, "start", state, info);
      const next = starredAfter(parent, index, state, info);
      if (next !== undefined) between = turnJoinedRun(node, next, between, "end", state, info);
    }
    const head = between.codePointAt(0) ?? Number.NaN;
    const open = encodeSides(outsideBefore, head, char);
    if (open.inside) between = characterReference(head) + between.slice(head > 0xffff ? 2 : 1);
    const tail = lastCodePoint(between);
    const close = encodeSides(outsideAfter, tail, char);
    if (close.inside) {
      between = between.slice(0, tail > 0xffff ? -2 : -1) + characterReference(tail);
    }
    state.attentionEncodeSurroundingInfo = { after: close.outside, before: open.outside };
    return before + between + after;
  };
  handle.peek = marker;
  return handle;
}

/** The marker of a strong or emphasis mark, for the writer option of that name, as
 *  `@milkdown/core`'s own handlers take it: the one the mark holds, which Milkdown's strong and
 *  emphasis marks hand the writer from their `marker` attribute, else the writer's option, else
 *  `*`. */
function heldMarker(option: "strong" | "emphasis"): Handle {
  return (node, _parent, state) => {
    const held = "marker" in node ? node.marker : undefined;
    return typeof held === "string" && held !== "" ? held : state.options[option] || "*";
  };
}

/** The marker each strong and emphasis mark holds (`heldMarker`). */
const HELD_MARKER = { strong: heldMarker("strong"), emphasis: heldMarker("emphasis") };

/**
 * The handlers both writers install: mdast-util-to-markdown's own text handler, which the
 * headless engine's writer has already and the live editor's takes in place of
 * `@milkdown/core`'s, strong and emphasis with the marker each mark holds (`heldMarker`), and
 * strikethrough with `~~`, in place of mdast-util-gfm-strikethrough's handler.
 */
export const attentionHandlers = {
  text: defaultHandlers.text,
  strong: attentionHandler({ construct: "strong", length: 2, marker: HELD_MARKER.strong }),
  emphasis: attentionHandler({ construct: "emphasis", length: 1, marker: HELD_MARKER.emphasis }),
  delete: attentionHandler({ construct: "strikethrough", length: 2, marker: () => "~" }),
};
