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
 * `attentionHandlers`, which both writers install, holds a text handler, mdast-util-to-markdown's
 * own with the additions for the marks beside a text below (`text`), which the live editor's
 * writer takes in place of Milkdown's, and this module's mark handlers.
 * mdast-util-gfm-strikethrough's handler writes `~~` with no rule at all, beside a no-break space
 * too; GFM's tildes open and close by the same flanking rules as an asterisk, so this module's
 * strikethrough handler is its strong handler with `~~`.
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
 * A strong or emphasis is normally written with `*`, including one held with `_`, since the
 * reader does not keep that attribute. `_` is kept where the junction or nesting rules need it,
 * or the mark's only text is delimiter characters. Touching marks of one type over plain text are
 * one written mark (`mergeWordMarks`), so they write `**ZedMore**`, not four joined closing and
 * opening markers, which the reader would take as text.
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
 * U+FFFD (`joinedRunReference`): `**Ze&#x64;***!More*`, `**Zed!***&#x4D;ore*`. Such a character,
 * which stays as it is, is punctuation to neither reader, so a reference on the other side of the
 * run would turn it for neither, and that side stays as it is too. Where the character stands
 * inside a strong or emphasis nested at that edge, beside which that mark has judged its own runs,
 * the words are written again with the character a reference (`referencedEdges`), so the nested
 * mark judges its runs beside the reference: `**Zed&#x1F600;*****&#x62;**&#x4D;id*`, a strong over
 * `Zed` and U+1F600, then an emphasis over a strong over `b` and over `Mid`.
 *
 * A backslash right before a character written as a reference would escape the reference's `&`:
 * mdast-util-to-markdown writes a backslash before a character other than ASCII punctuation as it
 * is, so the text `Zed\q` is written `Zed\q`, and with its `q` a reference, `Zed\&#x71;` reads as
 * `Zed&#x71;`. So wherever these handlers write a character as a reference, a backslash right
 * before it that no other backslash escapes is written as `\\`, which reads as one backslash
 * (`withReference`): `**Zed\\&#x71;***!Mid*`. A mark asks the phrasing to write the character
 * before it as a reference by replacing the last character of the text before it, so the text
 * handler writes that backslash as `\\` itself where the mark after it will ask
 * (`asksForCharacterBefore`): `x\\&#x61;**!b**`.
 *
 * A run of `_` opens and closes by a stricter rule than `*` (`underscoreForms`): never between two
 * letters, and a `_` beside it joins it, so `a_b_c` and `__Zed___More_` read as text. So a mark
 * held with `_` whose runs cannot open or close where they stand is written with `*`, save where
 * a strong or emphasis written with `*` touches it, of either kind (`keepsUnderscore`). With `*`
 * the two marks' runs would join into one, which between marks of one kind cannot turn at all
 * (`*Zed**More*` reads as one emphasis over `Zed**More`, by CommonMark's rule of three) and
 * between marks of two kinds turns only where the characters beside it let it (`*Zed***!More**x`
 * loses the strong). Kept with `_`, the mark's run stands beside the other's run of `*`,
 * punctuation, after which a run of `_` opens and before which it closes, and each character on
 * its other side that keeps a run of `_` from opening or closing is written as a reference, by
 * `encodeInfo`'s rule for `_` (`sidesUnder`), as in `*Zed*__!More__&#x78;`.
 *
 * Beside a mark of the other kind, a mark held with `_` is written with `*`, its run joined to the
 * other's and judged as any joined run, where `_` would not do: where a character that stays as it
 * is, such as U+0085, keeps its run of `_` from forming on its other side
 * (`underscoreBlockedBeside`), and where its run of `_` would touch a neighbour's run of `_` and
 * join it into one that does not turn, which a run of `_` does only between two punctuation
 * characters (`underscoreJoinTurns`): `**Zed**_Mid___Fo__*Ba*` reads as an emphasis over
 * `Mid___Fo`, where `**Zed**_Mid_**Fo***Ba*` reads back. Beside a mark of its own kind written with
 * `*` it keeps `_` all the same, and a character on its side of a run of `_` it joins is written as
 * a reference where it is not punctuation to both readers.
 *
 * Where a joined run does not turn as written, the reference it needs may stand right inside the
 * other run of a mark that holds one character alone, with U+0085 beyond that run. U+0085 is a
 * letter to the engine, so the reference would keep that run from opening or closing. There the
 * other mark is written with `_`, so the runs do not join (`underscoreForJoin`):
 * `**d**_😀_&#x79;` after U+0085.
 *
 * Where U+0085 right outside a run already keeps the engine from opening or closing it, goldmark
 * still reads the mark. The writer keeps that mark. It uses `_` for a strong or emphasis, or one
 * `~` for a strikethrough, where no other mark of the textblock can take that run
 * (`isolatesAsIsRun`). The engine then reads the lost mark's runs as text and pairs neither with
 * another mark's run.
 *
 * A text that ends in `*` is no such mark: its `*` is written escaped, so the run after it stands
 * alone and reads back, as `a\**b*c` does.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import {
  asciiPunctuation,
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";
import { decodeNumericCharacterReference } from "micromark-util-decode-numeric-character-reference";
import { addressSafeText } from "./address-text.js";
import { indexIn, type Parent, type Phrasing } from "./hard-break-before-html.js";
import { endsInAnEscape } from "./proof-mark-writer.js";

declare module "mdast-util-to-markdown" {
  interface ConstructNameMap {
    /** A strikethrough's words, the construct mdast-util-gfm-strikethrough's handler enters and
     *  its unsafe pattern for `~` names, which that package's own declarations add. */
    strikethrough: "strikethrough";
  }
}

/** A strong or emphasis node, the two marks whose run may be `*`. */
type StrongOrEmphasis = Extract<Phrasing, { type: "strong" | "emphasis" }>;

/** A text node. */
type TextNode = Parameters<typeof defaultHandlers.text>[0];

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
export function engineKind(code: number): Kind {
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
 *  (`joinSplitReferences`). */
function decodesAsReplacement(code: number): boolean {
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

/** Whether the character `code` beside a joined run is written as a reference where the run does
 *  not turn: one that is not punctuation to both readers, which a reference is, save one that stays
 *  as it is (`staysAsItIs`) and NaN, which stands for no character. */
function turnsByReference(code: number): boolean {
  return !Number.isNaN(code) && !staysAsItIs(code) && !punctuationToBoth(code);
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

/** The first character of `text`, NaN where it is empty: the whole character where `text` starts
 *  with a surrogate pair. */
function firstCodePoint(text: string): number {
  return text.codePointAt(0) ?? Number.NaN;
}

/** `code` as the hexadecimal character reference mdast-util-to-markdown writes. */
function characterReference(code: number): string {
  return `&#x${code.toString(16).toUpperCase()};`;
}

/** `words` with the character `code` that starts at its code unit `from` written as a reference,
 *  and a backslash right before it that no other backslash escapes written as `\\`, which reads as
 *  one backslash: as it is, it would escape the reference's `&` (`\&#x71;` reads as `&#x71;`). */
function withReference(words: string, from: number, code: number): string {
  const paired = endsInAnEscape(words, from) ? "\\" : "";
  const width = code > 0xffff ? 2 : 1;
  return words.slice(0, from) + paired + characterReference(code) + words.slice(from + width);
}

/** `words` with their last character, `code`, written as a reference (`withReference`). */
function withReferenceAtEnd(words: string, code: number): string {
  return withReference(words, words.length - (code > 0xffff ? 2 : 1), code);
}

/** A high surrogate written as it is and its low surrogate written as `containerPhrasing`'s
 *  reference, or the other way round. Each form holds one half of a surrogate pair alone, which no
 *  text of a document holds, so no literal text matches it. Both halves written as references,
 *  which literal text the writer writes without escaping its `&` may hold, as a code span, a link's
 *  destination or raw HTML may, is no such form: the writer never writes both halves of a pair as
 *  references (`highHalfAskedFor`), so the join leaves that text as it is. */
const SPLIT_PAIR =
  /([\uD800-\uDBFF])&#x(D[C-F][0-9A-F]{2});|&#x(D[89AB][0-9A-F]{2});([\uDC00-\uDFFF])/g;

/** `markdown` with each surrogate pair one half of which is written as a reference written as the
 *  reference of its whole character, or as the character itself where the readers decode that
 *  reference as U+FFFD (./whole-character-references.ts). */
export function joinSplitReferences(markdown: string): string {
  return markdown.replace(
    SPLIT_PAIR,
    (
      _pair,
      high: string | undefined,
      lowHex: string | undefined,
      highHex: string | undefined,
      low: string | undefined
    ) => {
      const highUnit = high?.charCodeAt(0) ?? Number.parseInt(highHex ?? "", 16);
      const lowUnit = low?.charCodeAt(0) ?? Number.parseInt(lowHex ?? "", 16);
      const point = (highUnit - 0xd800) * 0x400 + (lowUnit - 0xdc00) + 0x10000;
      return decodesAsReplacement(point) ? String.fromCodePoint(point) : characterReference(point);
    }
  );
}

/** The strong, emphasis and strikethrough marks whose writing last asked the phrasing to write
 *  the code unit right after them as a reference (`attentionEncodeSurroundingInfo.after`). The
 *  phrasing writes its children in order, so a mark's entry is the request it made last time the
 *  phrasing wrote it, before the siblings after it. */
const askedForAfter = new WeakSet<Parameters<Handle>[0]>();

/** Puts the request of `node`, a mark written as a delimiter run, for the code units right before
 *  and right after it to be written as references where the phrasing reads it
 *  (`attentionEncodeSurroundingInfo`), and keeps its request for the one after it
 *  (`askedForAfter`). */
function requestReferences(
  node: Parameters<Handle>[0],
  state: State,
  { after, before }: { readonly after: boolean; readonly before: boolean }
): void {
  if (after) askedForAfter.add(node);
  else askedForAfter.delete(node);
  state.attentionEncodeSurroundingInfo = { after, before };
}

/**
 * Whether `code`, the code unit right before `parent`'s child at `index`, is the low half of a
 * surrogate pair whose high half the phrasing already writes as a reference: the pair is the whole
 * text right before that child, and the strong, emphasis or strikethrough right before that text
 * asked for the text's first code unit (`askedForAfter`).
 *
 * A mark asks for the code unit beside it, and `containerPhrasing` writes that unit alone as a
 * reference, so a character outside the Basic Multilingual Plane alone between two marks that
 * both ask for it would be written as two references, one for each half. The mark after it asks
 * for nothing there instead: the high half's reference with the low half as it is is a form the
 * writer joins into the reference of the whole character (`joinSplitReferences`), punctuation to
 * both readers as the low half's reference is, or into the character itself where that reference
 * decodes as U+FFFD. So the writer never writes both halves of a pair as references, and the join
 * never meets that form, which literal text may hold.
 */
function highHalfAskedFor(parent: Parent | undefined, index: number, code: number): boolean {
  if (parent === undefined || code < 0xdc00 || code > 0xdfff) return false;
  const text = parent.children[index - 1];
  const mark = parent.children[index - 2];
  return (
    text?.type === "text" &&
    text.value.length === 2 &&
    firstCodePoint(text.value) > 0xffff &&
    mark !== undefined &&
    askedForAfter.has(mark)
  );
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
export function underscoreForms(outside: number, inside: number): boolean {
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

/** Whether `node`, a strong or emphasis that `parent` holds, is written with the marker `*`
 *  (`WRITTEN_MARKER`) before its handler's own rules for a mark written with `_`. */
function writtenWithStar(
  node: StrongOrEmphasis,
  parent: Parent,
  state: State,
  info: Info
): boolean {
  return WRITTEN_MARKER[node.type](node, parent, state, info) === "*";
}

/** The child right before `parent`'s child at `index` where it is a strong or emphasis whose
 *  writing, which `info.before` ends, ends in a run of `marker`, as one held with `_` ends in a run
 *  of `*` where it was written with `*`; else undefined. */
function markedBefore(
  parent: Parent,
  index: number,
  info: Info,
  marker: "*" | "_"
): StrongOrEmphasis | undefined {
  const prior = parent.children[index - 1];
  return isStrongOrEmphasis(prior) && info.before.endsWith(marker) ? prior : undefined;
}

/** The child right after `parent`'s child at `index`, this child being written with `*`, where it
 *  is a strong or emphasis written with `*` too: one held with `*`, and one held with `_` of the
 *  other kind that need not keep `_` (`underscoreBeforeOwnKind`) and gives way to the child after
 *  it (`yieldsUnderscore`), or whose run of `_` the characters beside it block
 *  (`underscoreBlockedBeside`), as the tree tells: this child's run of `*` at its start, and at its
 *  end the first character of a text after it, which the writer writes as it is where it is such a
 *  character. Else undefined: any other held with `_` keeps `_` there (`keepsUnderscore`). */
function starredAfter(
  parent: Parent,
  index: number,
  state: State,
  info: Info
): StrongOrEmphasis | undefined {
  const next = parent.children[index + 1];
  if (!isStrongOrEmphasis(next)) return undefined;
  if (writtenWithStar(next, parent, state, info)) return next;
  if (
    parent.children[index]?.type === next.type ||
    underscoreBeforeOwnKind(parent, index + 1, state, info)
  ) {
    return undefined;
  }
  const beyond = parent.children[index + 2];
  const after = beyond?.type === "text" ? firstCodePoint(beyond.value) : Number.NaN;
  return yieldsUnderscore(parent, index + 1, state, info) ||
    underscoreBlockedBeside(0x2a, underscoreEdge(next, "start")) ||
    underscoreBlockedBeside(after, underscoreEdge(next, "end"))
    ? next
    : undefined;
}

/** The child right after `parent`'s child at `index` where it is a strong or emphasis held with
 *  `_` that must keep `_` beside the child after it, a mark of its own kind held with `*`
 *  (`underscoreBeforeOwnKind`); else undefined. Where this child is written with `_` too, the two
 *  runs of `_` join into one. */
function underscoredAfter(
  parent: Parent,
  index: number,
  state: State,
  info: Info
): StrongOrEmphasis | undefined {
  const next = parent.children[index + 1];
  return isStrongOrEmphasis(next) &&
    !writtenWithStar(next, parent, state, info) &&
    underscoreBeforeOwnKind(parent, index + 1, state, info)
    ? next
    : undefined;
}

/** Whether a run of `_` between `outside` and `inside`, the characters on either side of it, is
 *  kept from opening or closing by a character that stays as it is: `outside` a line ending or a
 *  character whose reference decodes as U+FFFD (`staysAsItIs`), `inside` the latter
 *  (`decodesAsReplacement`). The run does not form with the references the rule writes
 *  (`encodeSides`), and would with that character a reference too, which is punctuation. A run of
 *  `*` forms beside more characters. A `_` outside, a neighbour's run of `_`, joins the run, which
 *  `underscoreJoinTurns` judges. */
function underscoreBlockedBeside(outside: number, inside: number): boolean {
  if (outside === 0x5f) return false;
  const sides = encodeSides(outside, inside, "_");
  const written = [sides.outside ? 0x26 : outside, sides.inside ? 0x26 : inside] as const;
  if (underscoreForms(...written)) return false;
  return underscoreForms(
    staysAsItIs(outside) ? 0x26 : written[0],
    decodesAsReplacement(inside) ? 0x26 : written[1]
  );
}

/** The character at the `edge` of `node`'s words that a run of `_` joined to its run there stands
 *  beside, as the tree tells it: a text's character, `~` beside a strikethrough, the run of a strong
 *  or emphasis nested there, `*` or `_`, punctuation either way, PUNCTUATION_EDGE beside another
 *  node, and NaN where there is none. */
function underscoreEdge(node: StrongOrEmphasis, edge: Edge): number {
  const child = edgeChild(node, edge);
  if (child === undefined) return Number.NaN;
  if (isStrongOrEmphasis(child)) return 0x5f;
  if (child.type === "delete") return 0x7e;
  if (child.type !== "text") return PUNCTUATION_EDGE;
  return edge === "start" ? firstCodePoint(child.value) : lastCodePoint(child.value);
}

/** Whether a run of `_` at the start or the end of `node`, `parent`'s child at `index`, cannot
 *  open or close as the tree tells it (`underscoreBlockedBeside`): beside the last or first
 *  character of a text there, a run of `*` beside a strong or emphasis, `~` beside a strikethrough,
 *  PUNCTUATION_EDGE beside another node, and NaN at the edge of `parent`'s words. */
function underscoreBlocked(node: StrongOrEmphasis, parent: Parent, index: number): boolean {
  return (["start", "end"] as const).some((edge) => {
    const beyond = parent.children[index + (edge === "start" ? -1 : 1)];
    let outside = Number.NaN;
    if (beyond?.type === "text") {
      outside = edge === "start" ? lastCodePoint(beyond.value) : firstCodePoint(beyond.value);
    } else if (isStrongOrEmphasis(beyond)) {
      outside = 0x2a;
    } else if (beyond?.type === "delete") {
      outside = 0x7e;
    } else if (beyond !== undefined) {
      outside = PUNCTUATION_EDGE;
    }
    return underscoreBlockedBeside(outside, underscoreEdge(node, edge));
  });
}

/** Whether the run of `_` that joins the closing run of one mark written with `_` to the opening
 *  run of the next, between `left` and `right`, the characters beyond it, closes the one and opens
 *  the other for both readers: by the flanking rules a run of `_` does both only between two
 *  punctuation characters. A joined run of one strong and one emphasis is three markers long, so
 *  CommonMark's rule of three never keeps it from turning. */
function underscoreJoinTurns(left: number, right: number): boolean {
  return [engineKind, goldmarkKind].every(
    (kindOf) =>
      kindInsideRun(left, kindOf) === "punctuation" &&
      kindInsideRun(right, kindOf) === "punctuation"
  );
}

/** Whether `parent`'s child at `index`, a strong or emphasis held with `_`, must be written with
 *  `_` beside the child after it, a mark of its own kind held with `*`: their two runs of `*` would
 *  join into one, which turns from the one mark to the other between no two characters, by
 *  CommonMark's rule of three (`**Zed****More**`). */
function underscoreBeforeOwnKind(parent: Parent, index: number, state: State, info: Info): boolean {
  const node = parent.children[index];
  const next = parent.children[index + 1];
  return (
    isStrongOrEmphasis(node) &&
    isStrongOrEmphasis(next) &&
    next.type === node.type &&
    writtenWithStar(next, parent, state, info)
  );
}

/** Whether `parent`'s child at `index`, a strong or emphasis held with `_`, gives way to the child
 *  after it, which must be written with `_` (`underscoreBeforeOwnKind`), where the run of `_` that
 *  would join the two runs of `_` does not turn (`underscoreJoinTurns`): it is written with `*`. */
function yieldsUnderscore(parent: Parent, index: number, state: State, info: Info): boolean {
  const node = parent.children[index];
  if (!isStrongOrEmphasis(node)) return false;
  const next = underscoredAfter(parent, index, state, info);
  return (
    next !== undefined &&
    !underscoreJoinTurns(underscoreEdge(node, "end"), underscoreEdge(next, "start"))
  );
}

/**
 * Whether `node`, a strong or emphasis written with `_` and `parent`'s child at `index`, whose run
 * of `_` cannot open or close where it stands, keeps `_`; `words` are its words as written. Beside
 * a mark of its own kind written with `*` it must: their runs of `*` would join into one that turns
 * between no two characters, by CommonMark's rule of three. Otherwise it keeps `_` where a strong
 * or emphasis written with `*` touches it, right before it (`markedBefore`) or right after it,
 * held with `*`, or where its run of `*` would join a neighbour's at a cost beside U+0085
 * (`underscoreForJoin`), save where a character beside one of its runs keeps a run of `_` from
 * forming there (`underscoreBlockedBeside`), and where its run of `_` would join a neighbour's
 * into one that does not turn (`underscoreJoinTurns`): after a mark written with `_`, as its
 * writing, which `info.before` ends, tells, and before one that must be written with `_`
 * (`yieldsUnderscore`). With `*` there, its run joins the run of `*` of a mark of the other kind,
 * which the joined run's rule turns (`joinedRunReference`).
 */
function keepsUnderscore(
  node: StrongOrEmphasis,
  parent: Parent,
  index: number,
  state: State,
  info: Info,
  words: string
): boolean {
  if (isolatesAsIsRun(node, parent, index, state, info)) return true;
  const prior = markedBefore(parent, index, info, "*");
  if (prior?.type === node.type || underscoreBeforeOwnKind(parent, index, state, info)) return true;
  if (
    underscoreBlockedBeside(lastCodePoint(info.before), firstCodePoint(words)) ||
    underscoreBlockedBeside(firstCodePoint(info.after), lastCodePoint(words))
  ) {
    return false;
  }
  const before = markedBefore(parent, index, info, "_");
  if (
    before !== undefined &&
    !underscoreJoinTurns(underscoreEdge(before, "end"), underscoreEdge(node, "start"))
  ) {
    return false;
  }
  if (yieldsUnderscore(parent, index, state, info)) return false;
  const next = parent.children[index + 1];
  return (
    prior !== undefined ||
    (isStrongOrEmphasis(next) && writtenWithStar(next, parent, state, info)) ||
    underscoreForJoin(node, parent, state, info)
  );
}

/** The textblocks whose inline content is one run of phrasing, within which delimiter runs pair. */
const TEXTBLOCKS: Readonly<Record<string, true>> = {
  paragraph: true,
  heading: true,
  tableCell: true,
};

/** Whether `node`, `parent`'s child at `index`, a strong, emphasis or strikethrough over one text,
 *  has a run that the engine cannot open or close beside U+0085, which stands right outside it in
 *  a text beside it: the engine takes U+0085 for a letter, so a run with whitespace or punctuation
 *  right inside it neither opens nor closes there, save a closing run right after a `*`, `_` or
 *  `~`, which micromark closes after any attention marker. goldmark takes U+0085 for whitespace
 *  and reads the run. */
function failsBesideNextLine(node: Phrasing, parent: Parent, index: number): boolean {
  if (index < 0 || !("children" in node) || node.children.length !== 1) return false;
  const [text] = node.children;
  if (text?.type !== "text") return false;
  return [-1, 1].some((direction) => {
    const beyond = parent.children[index + direction];
    if (beyond?.type !== "text") return false;
    const outside = direction < 0 ? lastCodePoint(beyond.value) : firstCodePoint(beyond.value);
    const inside = direction < 0 ? firstCodePoint(text.value) : lastCodePoint(text.value);
    if (outside !== 0x85 || engineKind(inside) === "other") return false;
    return (
      node.type === "delete" ||
      direction < 0 ||
      (inside !== 0x2a && inside !== 0x5f && inside !== 0x7e)
    );
  });
}

/**
 * Whether `node`, a strong, emphasis or strikethrough that `parent`, a paragraph, heading or table
 * cell, holds at `index`, is written with a run that no other mark of the textblock uses: `_` for a
 * strong or emphasis, one `~` for a strikethrough, which GFM pairs only with a run of one. One of
 * its runs fails beside U+0085 (`failsBesideNextLine`), so the engine reads the mark's runs as
 * text while goldmark reads the mark. Written with a run another mark also uses, the engine could
 * pair either of the lost mark's runs with that mark's, which would move or lose it; so no other
 * strong or emphasis of the textblock may hold `_`, fail so too, or be written with `_` beside a
 * joined run (`underscoreForJoin`), and no other strikethrough may fail so. Where another does,
 * the mark keeps its run.
 */
function isolatesAsIsRun(
  node: Phrasing,
  parent: Parent,
  index: number,
  state: State,
  info: Info
): boolean {
  if (!TEXTBLOCKS[parent.type] || !failsBesideNextLine(node, parent, index)) return false;
  const clashes = (list: readonly Phrasing[], holder: Parent): boolean =>
    list.some((other, at) => {
      if (other === node) return false;
      if (node.type === "delete" ? other.type === "delete" : isStrongOrEmphasis(other)) {
        if (failsBesideNextLine(other, holder, at)) return true;
        if (
          isStrongOrEmphasis(other) &&
          ((HELD_MARKER[other.type](other, holder, state, info) === "_" &&
            !underscoreBlocked(other, holder, at)) ||
            underscoreForJoin(other, holder, state, info))
        ) {
          return true;
        }
      }
      return "children" in other && clashes(other.children as Phrasing[], other as Parent);
    });
  return !clashes(parent.children, parent);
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
export const PUNCTUATION_EDGE = 0x21;

/**
 * The character beyond a run of `*` at the `edge` of `node`'s words, `node` being `parent`'s child
 * written with `*`, as the tree holds it: `~` where a strikethrough stands there, PUNCTUATION_EDGE
 * where another node written with punctuation does. A strong or emphasis held with `*` nested at
 * that edge adds its own run of `*` to the run, so the character is the one beyond its run in turn.
 * Undefined where the tree does not tell the character as it is written: beyond a strong or
 * emphasis held with `_` nested there, which is written with `_` or `*` by its own surroundings;
 * and in a text of one character, which the phrasing may write as a reference for a mark on its
 * other side, a neighbour's request (`attentionEncodeSurroundingInfo`) or a joined run's
 * (`joinedRunReference`), save punctuation to both readers and a character whose reference decodes
 * as U+FFFD (`decodesAsReplacement`), neither of which any of them writes as a reference.
 *
 * A text of one character that `node` holds alone, with a text beyond `node`'s other run
 * (`loneCharacter`), does tell it: nothing inside `node` stands on its other side, and that run
 * joins no other, so only the joined run at this edge may write it as a reference, and both of that
 * run's handlers judge it from this same character. Whitespace right inside a run is written as a
 * reference whatever the judgment, which reads it as punctuation (`kindInsideRun`). So the
 * character is written as a reference only where the joined run does not turn without one, and
 * never where it would turn as it is: beside U+0085 beyond that other run, which the engine takes
 * for a letter, such a reference would keep that other run from opening or closing for the engine.
 * Where the run does not turn as it is either, the other mark is written with `_` instead where it
 * can be (`underscoreForJoin`).
 */
function beyondRun(
  node: StrongOrEmphasis,
  edge: Edge,
  parent: Parent,
  state: State,
  info: Info
): number | undefined {
  const child = edgeChild(node, edge);
  if (child === undefined) return undefined;
  if (isStrongOrEmphasis(child)) {
    return writtenWithStar(child, node, state, info)
      ? beyondRun(child, edge, node, state, info)
      : undefined;
  }
  if (child.type === "delete") return 0x7e;
  if (child.type !== "text") return PUNCTUATION_EDGE;
  const { value } = child;
  const code = edge === "start" ? firstCodePoint(value) : lastCodePoint(value);
  if (
    value.length > (code > 0xffff ? 2 : 1) ||
    punctuationToBoth(code) ||
    decodesAsReplacement(code)
  ) {
    return code;
  }
  return loneCharacter(node, edge, parent, state)?.code;
}

/** Where `node`, `parent`'s child, holds one text of one character alone, and a text stands beyond
 *  its run at the edge other than `edge`: that character, and the character of that text beside
 *  the run. Undefined otherwise. */
function loneCharacter(
  node: StrongOrEmphasis,
  edge: Edge,
  parent: Parent,
  state: State
): { readonly code: number; readonly outside: number } | undefined {
  const [child] = node.children;
  if (node.children.length !== 1 || child?.type !== "text") return undefined;
  const code = firstCodePoint(child.value);
  if (child.value.length !== (code > 0xffff ? 2 : 1)) return undefined;
  const index = indexIn(parent, node, state);
  const beyond = index < 0 ? undefined : parent.children[index + (edge === "start" ? 1 : -1)];
  if (beyond?.type !== "text") return undefined;
  const outside = edge === "start" ? firstCodePoint(beyond.value) : lastCodePoint(beyond.value);
  return { code, outside };
}

/**
 * Whether the reference that a joined run at the `edge` of `node`'s words writes for its character
 * where the run does not turn (`turnsByReference`) keeps `node`'s other run from opening or closing
 * for the engine: `node` holds that one character alone (`loneCharacter`), so the reference stands
 * right inside its other run too, and beyond that run stands a character that stays as it is and
 * that the engine takes for a letter, U+0085 among them, beside which the engine opens and closes no
 * run of `*` with punctuation inside it.
 */
function strandsOtherRun(
  node: StrongOrEmphasis,
  edge: Edge,
  parent: Parent,
  state: State
): boolean {
  const lone = loneCharacter(node, edge, parent, state);
  return (
    lone !== undefined &&
    turnsByReference(lone.code) &&
    decodesAsReplacement(lone.outside) &&
    engineKind(lone.outside) === "other"
  );
}

/**
 * Whether `node`, `parent`'s child, a strong or emphasis held with `*`, is written with `_` beside a
 * touching strong or emphasis of the other kind written with `*`, so that their runs do not join:
 * where the joined run would not turn for both readers as it stands (`joinedRunTurns`), the
 * reference it would write on the other mark's side would keep that mark's other run from opening
 * or closing for the engine (`strandsOtherRun`), the one on this mark's side would not, and this
 * mark's run of `_` opens and closes at both of its edges (`underscoreBlocked`). Its run of `_` then
 * stands beside the other's run of `*`, punctuation to both readers, beside which each opens and
 * closes, and the handler's rules for `_` write the character on its other side as a reference
 * where `_` needs one (`keepsUnderscore`): `**d**_😀_&#x79;` after U+0085, where `**&#x64;***😀*y`
 * loses the strong to the engine and `**d***😀*y` the emphasis to goldmark. The other mark is
 * written with `*` where it holds `*`, or holds `_` and its run of `_` cannot open or close
 * (`underscoreBlocked`): the marker it holds decides, not its own neighbours, so the judgments of
 * the two marks do not depend on each other.
 */
function underscoreForJoin(
  node: StrongOrEmphasis,
  parent: Parent,
  state: State,
  info: Info
): boolean {
  const index = indexIn(parent, node, state);
  if (index < 0 || underscoreBlocked(node, parent, index)) return false;
  return (["start", "end"] as const).some((edge) => {
    const at = index + (edge === "start" ? -1 : 1);
    const other = parent.children[at];
    if (!isStrongOrEmphasis(other) || other.type === node.type) return false;
    if (
      HELD_MARKER[other.type](other, parent, state, info) !== "*" &&
      !underscoreBlocked(other, parent, at)
    ) {
      return false;
    }
    const [first, second] = edge === "start" ? [other, node] : [node, other];
    const left = beyondRun(first, "end", parent, state, info);
    const right = beyondRun(second, "start", parent, state, info);
    if (left !== undefined && right !== undefined && joinedRunTurns(left, right)) return false;
    return (
      strandsOtherRun(other, edge === "start" ? "end" : "start", parent, state) &&
      !strandsOtherRun(node, edge, parent, state)
    );
  });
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

/** The strong and emphasis marks nested at the `edge` of `words`, `node`'s words as written, each
 *  written with `*`: how many code units their runs are, past the first `depth`, and the innermost
 *  of them, or `node` where none is. */
function nestedStarRuns(
  node: StrongOrEmphasis,
  words: string,
  edge: Edge,
  depth = 0
): { readonly depth: number; readonly innermost: StrongOrEmphasis } {
  const child = edgeChild(node, edge);
  if (!isStrongOrEmphasis(child)) return { depth, innermost: node };
  const run = child.type === "strong" ? "**" : "*";
  const from = edge === "start" ? depth : words.length - depth - run.length;
  return from >= 0 && words.startsWith(run, from)
    ? nestedStarRuns(child, words, edge, depth + run.length)
    : { depth, innermost: node };
}

/** A character beyond a joined run that is written as a reference: the code unit of the words as
 *  written that it starts at, and, where it stands inside strong or emphasis marks nested at that
 *  edge of the words, the text that holds it. */
interface JoinedRunReference {
  readonly from: number;
  readonly code: number;
  readonly nested: TextNode | undefined;
}

/**
 * Where `words`, the words of one of `first` and `second` as written, two touching strong or
 * emphasis marks written with `*`, have the character beyond their joined run at its `edge`
 * written as a reference: where the run does not close `first` and open `second` for both readers
 * (`joinedRunTurns`) and the character is not punctuation to both, `first`'s words at their end,
 * `second`'s at their start. A reference is punctuation to both readers, and the run turns between
 * two punctuation characters. A line ending stays as it is, and so does a character whose reference
 * decodes as U+FFFD (`staysAsItIs`). Beside the latter on the other side, which is punctuation to
 * neither reader, a reference turns the run for neither, so the character stays as it is too.
 *
 * Both marks' handlers judge the run from the same two characters of the tree (`beyondRun`), so
 * they agree whether it turns, and each writes its own side. Where the tree does not tell one of
 * the two, both write their own as a reference where it is not punctuation, which turns the run
 * whatever the other is. Right after a `*`, `_` or `~`, as it is or escaped, both readers let the
 * run close (micromark's attention markers, which Go's reader follows), and it opens before any
 * character but whitespace, which right inside a run is a reference already: there it turns
 * whatever follows.
 *
 * Where the character stands inside strong or emphasis marks nested at that edge, the innermost of
 * them has already judged its runs beside it, and where it is that mark's only character, its
 * other run stands beside it too. So the reference names the text that holds it, which the
 * handler writes again with that character a reference (`referencedEdges`), and the nested mark
 * judges its runs beside the reference.
 */
function joinedRunReference(
  first: StrongOrEmphasis,
  second: StrongOrEmphasis,
  parent: Parent,
  words: string,
  edge: Edge,
  state: State,
  info: Info
): JoinedRunReference | undefined {
  const left = beyondRun(first, "end", parent, state, info);
  if (left === 0x2a || left === 0x5f || left === 0x7e) return undefined;
  const right = beyondRun(second, "start", parent, state, info);
  if (left !== undefined && right !== undefined && joinedRunTurns(left, right)) return undefined;
  const other = edge === "start" ? left : right;
  if (other !== undefined && decodesAsReplacement(other)) return undefined;
  const { depth, innermost } = nestedStarRuns(edge === "start" ? second : first, words, edge);
  const at = edge === "start" ? depth : words.length - depth;
  const code =
    edge === "start" ? (words.codePointAt(at) ?? Number.NaN) : codePointBefore(words, at);
  if (!turnsByReference(code)) return undefined;
  const from = edge === "start" ? at : at - (code > 0xffff ? 2 : 1);
  if (depth === 0) return { from, code, nested: undefined };
  const nested = edgeChild(innermost, edge);
  return nested?.type === "text" ? { from, code, nested } : undefined;
}

/**
 * The handler of a mark written as a delimiter run, as mdast-util-to-markdown's strong and
 * emphasis handlers (`lib/handle/strong.js`, `lib/handle/emphasis.js`) write it: the run, the
 * words through the writer's own phrasing, and the run again.
 *
 * A mark whose marker is `_` is written so where both of its runs can open and close as they
 * stand (`underscoreForms`). Otherwise it is written with `*`, which opens and closes beside more
 * characters, save where a strong or emphasis written with `*` touches it, of either kind
 * (`keepsUnderscore`): there it keeps `_`, so that its run does not join the other's run of `*`
 * into one, which may close the one mark and open the other for neither reader, and stands beside
 * punctuation, the other's run, instead; unless `_` would do no better, beside a mark of the other
 * kind. Where it keeps `_` beside a neighbour's run of `_`, it writes its character beside the
 * joined run as a reference where that is not punctuation to both readers.
 *
 * A run of `*` or `~`, and a run of `_` that touches such a mark, has `encodeSides` for its marker
 * at both runs. A character inside a run that keeps it from forming is written as a reference
 * here, the whole character's where it is outside the Basic Multilingual Plane. One outside it is
 * written so by the phrasing around the mark, which reads `attentionEncodeSurroundingInfo` and
 * writes a half of a surrogate pair there, which the writer then joins into the whole character's
 * reference, or into the character itself where that reference decodes as U+FFFD
 * (./whole-character-references.ts). The mark asks for no low half whose high half the mark before
 * a text of that one character asked for (`highHalfAskedFor`), so the phrasing writes one half of
 * a pair as a reference at most.
 *
 * Where a strong or emphasis written with `*` touches this mark, written with `*` too, their two
 * runs are one, which must close the first and open the second for both readers, and turns only
 * between two letters or two punctuation characters (`joinedRunTurns`), or right after a `*`, `_`
 * or `~` (`joinedRunReference`): each of the two handlers writes the character on its own side of
 * that run as a reference where the run does not turn and the character is not punctuation to
 * both readers, the first at its closing run and the second at its opening run. Where that
 * character stands inside a mark nested at that edge, the words are written again with it a
 * reference (`referencedEdges`). A strong or emphasis whose held marker is `*` is written so, and
 * the next sibling held with `_` is written with `*` where it would not keep `_` beside this one's
 * run (`starredAfter`).
 */
function attentionHandler({ construct, length, marker }: DelimiterRun): Handle & { peek: Handle } {
  /** The mark written with `char`: its opening run, its words and its closing run. The words have
   *  each surrogate pair a nested run split into references joined (`joinSplitReferences`), so the
   *  rules below judge the runs beside the character as it is written. */
  const written = (
    node: Parameters<Handle>[0],
    state: State,
    info: Info,
    char: string,
    runLength: number
  ): [string, string, string] => {
    const run = char.repeat(runLength);
    const exit = state.enter(construct);
    const tracker = state.createTracker(info);
    const before = tracker.move(run);
    const between = tracker.move(
      joinSplitReferences(
        state.containerPhrasing(node, { ...tracker.current(), after: char, before })
      )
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
    const outsideAfter = firstCodePoint(info.after);
    const index = parent === undefined ? -1 : indexIn(parent, node, state);
    let char = marker(node, parent, state, info);
    const runLength =
      construct === "strikethrough" &&
      parent !== undefined &&
      isolatesAsIsRun(node, parent, index, state, info)
        ? 1
        : length;
    let runs = written(node, state, info, char, runLength);
    if (char === "_") {
      const words = runs[1];
      if (
        underscoreForms(outsideBefore, firstCodePoint(words)) &&
        underscoreForms(outsideAfter, lastCodePoint(words))
      ) {
        requestReferences(node, state, { after: false, before: false });
        return runs.join("");
      }
      if (
        parent === undefined ||
        index < 0 ||
        !keepsUnderscore(node, parent, index, state, info, words)
      ) {
        char = "*";
        runs = written(node, state, info, char, runLength);
      }
    }
    let [before, between, after] = runs;
    // A run of `_` joined to a neighbour's run of `_`, which this mark must keep beside a mark of
    // its own kind (`keepsUnderscore`), turns only between two punctuation characters
    // (`underscoreJoinTurns`): the character on this mark's side of it is written as a reference
    // where it is not punctuation to both readers.
    if (char === "_" && parent !== undefined && index >= 0) {
      const head = firstCodePoint(between);
      if (markedBefore(parent, index, info, "_") !== undefined && turnsByReference(head)) {
        between = withReference(between, 0, head);
      }
      const tail = lastCodePoint(between);
      if (underscoredAfter(parent, index, state, info) !== undefined && turnsByReference(tail)) {
        between = withReferenceAtEnd(between, tail);
      }
    }
    // A joined run's reference goes first: where it is the words' only character, it stands at
    // the other run too, which the rule below then judges beside it.
    if (char === "*" && parent !== undefined && index >= 0) {
      const joined: [StrongOrEmphasis, StrongOrEmphasis, Edge][] = [];
      const prior = markedBefore(parent, index, info, "*");
      if (prior !== undefined) joined.push([prior, node, "start"]);
      const next = starredAfter(parent, index, state, info);
      if (next !== undefined) joined.push([node, next, "end"]);
      const holders = joined.flatMap(([first, second, edge]) => {
        const holder = joinedRunReference(
          first,
          second,
          parent,
          between,
          edge,
          state,
          info
        )?.nested;
        return holder === undefined || referencedEdges[edge].has(holder) ? [] : [{ holder, edge }];
      });
      if (holders.length > 0) {
        for (const { holder, edge } of holders) referencedEdges[edge].add(holder);
        try {
          [before, between, after] = written(node, state, info, char, runLength);
        } finally {
          for (const { holder, edge } of holders) referencedEdges[edge].delete(holder);
        }
      }
      for (const [first, second, edge] of joined) {
        const reference = joinedRunReference(first, second, parent, between, edge, state, info);
        if (reference !== undefined && reference.nested === undefined) {
          between = withReference(between, reference.from, reference.code);
        }
      }
    }
    const head = firstCodePoint(between);
    const open = encodeSides(outsideBefore, head, char);
    if (open.inside) between = withReference(between, 0, head);
    const tail = lastCodePoint(between);
    const close = encodeSides(outsideAfter, tail, char);
    if (close.inside) between = withReferenceAtEnd(between, tail);
    requestReferences(node, state, {
      after: close.outside,
      before: open.outside && !highHalfAskedFor(parent, index, outsideBefore),
    });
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

/** A BMP letter-like character to both classifications, not the raw controls whose runs have
 *  their own rules. Symbols outside the BMP keep those junction rules too. */
function wordJunction(code: number): boolean {
  return code <= 0xffff && code !== 0x85 &&
    engineKind(code) === "other" && goldmarkKind(code) === "other";
}

/** Whether a sibling run holds a control whose delimiters have a separate repair. */
function holdsRawControl(node: Phrasing): boolean {
  return node.type === "text" ? /[\v\u0085]/.test(node.value) :
    "children" in node && (node.children as Phrasing[]).some(holdsRawControl);
}

/** Whether `_` is still an input to the delimiter rules: a delimiter-only mark, a nested mark,
 *  or a touching mark at a junction other than two letters. */
function needsHeldUnderscore(node: StrongOrEmphasis, parent: Parent, index: number): boolean {
  if (parent.children.some(holdsRawControl)) return true;
  if (isStrongOrEmphasis(parent as Phrasing) || node.children.some(isStrongOrEmphasis)) return true;
  if (node.children.every((child) => child.type === "text") &&
      /^[*_~\\`]+$/.test(node.children.map((child) => (child as TextNode).value).join(""))) return true;
  return (["start", "end"] as const).some((edge) => {
    const other = parent.children[index + (edge === "start" ? -1 : 1)];
    if (!isStrongOrEmphasis(other)) return false;
    const left = underscoreEdge(edge === "start" ? other : node, "end");
    const right = underscoreEdge(edge === "start" ? node : other, "start");
    return !wordJunction(left) || !wordJunction(right);
  });
}

/** Touching same-type marks over plain text are one mark to the reader, whatever their stored
 *  markers and junction. Merge those mdast siblings before their handlers run, so their closing
 *  and opening runs never join into literal markers. Raw-control textblocks keep their nesting
 *  repair unchanged. */
export function mergeWordMarks(children: readonly Phrasing[]): Phrasing[] {
  if (children.some(holdsRawControl)) return children as Phrasing[];
  const plain = (node: Phrasing | undefined): node is StrongOrEmphasis =>
    isStrongOrEmphasis(node) && node.children.every((child) => child.type === "text");
  const out: Phrasing[] = [];
  for (const node of children) {
    const prior = out.at(-1);
    if (plain(prior) && plain(node) && prior.type === node.type) {
      out[out.length - 1] = { ...prior, children: [...prior.children, ...node.children] };
    } else {
      out.push(node);
    }
  }
  return out;
}

/** The marker a strong or emphasis is written with before its handler's rules for `_`: normally
 *  `*`, even where held with `_`; `_` where a junction or nesting needs the held marker, where
 *  a mark holds only delimiter characters, or where the joined run's reference would strand a
 *  run beside U+0085 (`underscoreForJoin`). */
function writtenMarker(option: "strong" | "emphasis"): Handle {
  const held = heldMarker(option);
  return (node, parent, state, info) => {
    const marker = held(node, parent, state, info);
    if (parent === undefined || !isStrongOrEmphasis(node)) return "*";
    const index = indexIn(parent, node, state);
    if (isolatesAsIsRun(node, parent, index, state, info) ||
        underscoreForJoin(node, parent, state, info)) return "_";
    return marker === "_" && needsHeldUnderscore(node, parent, index) ? "_" : "*";
  };
}

/** The marker each strong and emphasis mark is written with (`writtenMarker`). */
const WRITTEN_MARKER = { strong: writtenMarker("strong"), emphasis: writtenMarker("emphasis") };

/** The text nodes whose first or last character the writing of a mark's words under way writes
 *  as a reference: the character beyond a joined run inside a strong or emphasis nested at that
 *  edge of the words (`joinedRunReference`). */
const referencedEdges: Readonly<Record<Edge, WeakSet<TextNode>>> = {
  start: new WeakSet(),
  end: new WeakSet(),
};

/** Whether the strong, emphasis or strikethrough `next`, `parent`'s child right after a text whose
 *  writing ends in `before`, asks for that character to be written as a reference
 *  (`attentionEncodeSurroundingInfo`). It writes the mark, as the phrasing will right after the
 *  text, and puts the request back as it found it: the phrasing reads the request after each
 *  child it writes, so one left here would be taken for the text's. The character after the mark,
 *  which the phrasing has not found yet, does not change that request. */
function asksForCharacterBefore(
  next: Phrasing,
  parent: Parent,
  state: State,
  info: Info,
  before: string
): boolean {
  const request = state.attentionEncodeSurroundingInfo;
  state.handle(next, parent, state, { ...info, before, after: "" });
  const asks = state.attentionEncodeSurroundingInfo?.before === true;
  state.attentionEncodeSurroundingInfo = request;
  return asks;
}

/**
 * mdast-util-to-markdown's text handler, with five additions. An `@` inside a bare `dispatch://`
 * address is written as itself (./address-text.ts). The engine drops a byte-order mark
 * that opens its input (micromark's preprocessing), which goldmark keeps, so one that opens the
 * document, the first text of its first line, is written as a reference, which both read as the
 * character. A space or tab that opens or ends a table cell's words is written as a reference: the
 * reader trims the whitespace at a cell's edges, and the writer pads cells with spaces of its own.
 * A cell's words are its paragraph's, which the cell's handler writes inside `tableCell`
 * (`inCellWords`).
 * It writes the first or last character a mark's handler names as a reference
 * (`referencedEdges`). And where the text ends in a backslash that no other backslash escapes and a
 * character other than ASCII punctuation, which the strong, emphasis or strikethrough after it
 * asks for as a reference, it writes that backslash as `\\`: the phrasing writes the reference in
 * place of the character, and the backslash as it is would escape the reference's `&`.
 */
function text(node: TextNode, parent: Parent | undefined, state: State, info: Info): string {
  let value = addressSafeText(node, parent, state, info);
  const index = parent === undefined ? -1 : indexIn(parent, node, state);
  if (value.startsWith("\uFEFF") && index === 0 && info.now.line === 1 && info.now.column === 1) {
    value = withReference(value, 0, 0xfeff);
  }
  if (inCellWords(parent, state)) {
    if (index === 0 && /^[\t ]/.test(value)) value = withReference(value, 0, value.charCodeAt(0));
    if (index === parent.children.length - 1 && /[\t ]$/.test(value)) {
      value = withReferenceAtEnd(value, value.charCodeAt(value.length - 1));
    }
  }
  const first = firstCodePoint(node.value);
  if (referencedEdges.start.has(node) && value.codePointAt(0) === first) {
    value = withReference(value, 0, first);
  }
  const last = lastCodePoint(node.value);
  if (referencedEdges.end.has(node) && lastCodePoint(value) === last) {
    value = withReferenceAtEnd(value, last);
  }
  const next = parent?.children[index + 1];
  const end = lastCodePoint(value);
  if (
    parent === undefined ||
    (!isStrongOrEmphasis(next) && next?.type !== "delete") ||
    Number.isNaN(end) ||
    (end <= 0xffff && asciiPunctuation(end))
  ) {
    return value;
  }
  const at = value.length - (end > 0xffff ? 2 : 1);
  return endsInAnEscape(value, at) &&
    asksForCharacterBefore(next, parent, state, info, value.slice(-1))
    ? `${value.slice(0, at)}\\${value.slice(at)}`
    : value;
}

/** Whether `parent` holds a table cell's words: the cell itself, or the paragraph the editor's
 *  table cell holds, which mdast-util-gfm-table's cell handler writes right inside `tableCell`. */
function inCellWords(parent: Parent | undefined, state: State): parent is Parent {
  if (parent?.type === "tableCell") return true;
  const stack = state.stack;
  return parent?.type === "paragraph" && stack.at(-2) === "paragraph" && stack.at(-4) === "tableCell";
}

/**
 * The handlers both writers install: the text handler (`text`), which the live editor's writer
 * takes in place of `@milkdown/core`'s, strong and emphasis with the marker each mark holds, save
 * where its run would join a neighbour's at a cost beside U+0085 (`writtenMarker`), and
 * strikethrough with `~~`, in place of mdast-util-gfm-strikethrough's handler.
 */
export const attentionHandlers = {
  text,
  strong: attentionHandler({ construct: "strong", length: 2, marker: WRITTEN_MARKER.strong }),
  emphasis: attentionHandler({
    construct: "emphasis",
    length: 1,
    marker: WRITTEN_MARKER.emphasis,
  }),
  delete: attentionHandler({ construct: "strikethrough", length: 2, marker: () => "~" }),
};
