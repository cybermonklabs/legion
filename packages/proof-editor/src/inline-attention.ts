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
 * byte-order mark for a letter. `encodeInfo` asks the engine's classification alone, so it wrote
 * `see a**😀Zed** here`, whose `**` goldmark reads as literal delimiters between a letter and
 * punctuation. The handlers here ask both: a character is written as a reference where either
 * classification asks for one (`encodeSides`). A reference is punctuation to both readers, so one
 * written for either keeps the run opening and closing for the other.
 *
 * `@milkdown/core` registers text, strong and emphasis handlers of its own in the live editor's
 * `remarkStringifyOptionsCtx`, which do none of this: its text handler writes a text that ends in
 * whitespace as it is, and its strong and emphasis handlers put the run beside whatever stands
 * there. So the live editor wrote each of the shapes above as Markdown that reads back without
 * the mark, or without the spaces. `liveInlineHandlers` gives the live editor
 * mdast-util-to-markdown's own text handler and this module's mark handlers in their place.
 * mdast-util-gfm-strikethrough's handler writes `~~` with no rule at all, in both writers, so it
 * wrote `~~` beside a no-break space as well; GFM's tildes open and close by the same flanking
 * rules as an asterisk, so this module's strikethrough handler is its strong handler with `~~`.
 *
 * A line ending beside a run stays as it is. Where the words start or end with whitespace, the
 * rule writes the character outside the run as a reference too, but a line ending there needs
 * none: it is whitespace to the flanking rules, beside which the run opens and closes once the
 * whitespace inside is a reference. And a reference there would end the hard break: after its
 * backslash, `\&#xA;` reads as an escaped `&` and the text `#xA;`, so the break is lost. So
 * `encodeSides` never writes a line ending outside a run as a reference. Both writers install
 * `attentionHandlers`; the live editor takes it with the text handler (`liveInlineHandlers`).
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";

declare module "mdast-util-to-markdown" {
  interface ConstructNameMap {
    /** A strikethrough's words, the construct mdast-util-gfm-strikethrough's handler enters and
     *  its unsafe pattern for `~` names, which that package's own declarations add. */
    strikethrough: "strikethrough";
  }
}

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
 *  symbol (`util.IsPunctRune`), as U+1F600 is, and a letter otherwise. Its whitespace is Go's
 *  `unicode.IsSpace` (`util.IsSpaceRune`), which holds U+0085 and not the byte-order mark, where
 *  JavaScript's `\s`, the engine's, holds the byte-order mark and not U+0085. Any other character
 *  the rule takes as the engine does. */
function goldmarkKind(code: number): Kind {
  if (code > 0xffff) {
    return PUNCTUATION_OR_SYMBOL.test(String.fromCodePoint(code)) ? "punctuation" : "other";
  }
  if (code === 0x85) return "whitespace";
  return code === 0xfeff ? "other" : engineKind(code);
}

/**
 * Which characters beside a run of `*` or `~`, as one reader classifies them, keep it from
 * opening or closing, and are written as references: the rule of mdast-util-to-markdown's
 * `encodeInfo` (`lib/util/encode-info.js`) for a marker other than `_`, which the package does
 * not export.
 *
 * - Whitespace inside keeps any run from forming: it is written as a reference, and so is a
 *   letter or whitespace outside, which would then stand beside punctuation.
 * - Punctuation inside forms only with whitespace or punctuation outside, so a letter outside is
 *   written as a reference.
 * - Anything else inside forms whatever stands outside.
 */
function sidesUnder(outside: Kind, inside: Kind): EncodeSides {
  if (inside === "whitespace") return outside === "punctuation" ? INSIDE : BOTH;
  return inside === "punctuation" && outside === "other" ? OUTSIDE : NEITHER;
}

/** Which of `outside` and `inside`, the characters on either side of a run of `*` or `~`, are
 *  written as references: each side the engine's classification or goldmark's asks for
 *  (`sidesUnder`), save a line ending outside, beside which the run forms as it is. The line
 *  feed and carriage return are tested as code points: micromark-util-character's
 *  `markdownLineEnding` takes micromark's own codes for them. */
function encodeSides(outside: number, inside: number): EncodeSides {
  const engine = sidesUnder(engineKind(outside), engineKind(inside));
  const goldmark = sidesUnder(goldmarkKind(outside), goldmarkKind(inside));
  return {
    inside: engine.inside || goldmark.inside,
    outside: (engine.outside || goldmark.outside) && outside !== 10 && outside !== 13,
  };
}

/** The last character of `text`, NaN where it is empty: the whole character where `text` ends
 *  in a surrogate pair. */
function lastCodePoint(text: string): number {
  const pair = text.codePointAt(text.length - 2) ?? 0;
  return pair > 0xffff ? pair : text.charCodeAt(text.length - 1);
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
  /** The marker, which the phrasing before the mark peeks at too. */
  readonly peek: Handle;
  /** mdast-util-to-markdown's own handler of the mark, which writes it where the marker is `_`:
   *  a run of `_` opens and closes by a stricter rule than `encodeSides` holds. */
  readonly underscore?: Handle;
}

/**
 * The handler of a mark written as a delimiter run, as mdast-util-to-markdown's strong and
 * emphasis handlers (`lib/handle/strong.js`, `lib/handle/emphasis.js`) write it: the run, the
 * words through the writer's own phrasing, and the run again, with `encodeSides` at both runs.
 * A character inside a run that keeps it from forming is written as a reference here, the whole
 * character's where it is outside the Basic Multilingual Plane. One outside it is written so by
 * the phrasing around the mark, which reads `attentionEncodeSurroundingInfo` and writes a half of
 * a surrogate pair there, which the writer then joins into the whole character's reference
 * (./whole-character-references.ts).
 */
function attentionHandler({
  construct,
  length,
  peek,
  underscore,
}: DelimiterRun): Handle & { peek: Handle } {
  const handle = (
    node: Parameters<Handle>[0],
    parent: Parameters<Handle>[1],
    state: State,
    info: Info
  ): string => {
    const marker = peek(node, parent, state, info);
    if (marker === "_" && underscore !== undefined) return underscore(node, parent, state, info);
    const run = marker.repeat(length);
    const exit = state.enter(construct);
    const tracker = state.createTracker(info);
    const before = tracker.move(run);
    let between = tracker.move(
      state.containerPhrasing(node, { ...tracker.current(), after: marker, before })
    );
    const head = between.codePointAt(0) ?? Number.NaN;
    const open = encodeSides(lastCodePoint(info.before), head);
    if (open.inside) between = characterReference(head) + between.slice(head > 0xffff ? 2 : 1);
    const tail = lastCodePoint(between);
    const close = encodeSides(info.after.codePointAt(0) ?? Number.NaN, tail);
    if (close.inside) {
      between = between.slice(0, tail > 0xffff ? -2 : -1) + characterReference(tail);
    }
    const after = tracker.move(run);
    exit();
    state.attentionEncodeSurroundingInfo = { after: close.outside, before: open.outside };
    return before + between + after;
  };
  handle.peek = peek;
  return handle;
}

/**
 * The handlers of the three marks written as a delimiter run, which both writers install. Strong
 * and emphasis take their marker as mdast-util-to-markdown's own handlers do, from the writer's
 * options, and leave a run of `_` to those handlers; strikethrough writes `~~`, in place of
 * mdast-util-gfm-strikethrough's handler.
 */
export const attentionHandlers = {
  strong: attentionHandler({
    construct: "strong",
    length: 2,
    peek: (_node, _parent, state) => state.options.strong || "*",
    underscore: defaultHandlers.strong,
  }),
  emphasis: attentionHandler({
    construct: "emphasis",
    length: 1,
    peek: (_node, _parent, state) => state.options.emphasis || "*",
    underscore: defaultHandlers.emphasis,
  }),
  delete: attentionHandler({ construct: "strikethrough", length: 2, peek: () => "~" }),
};

/**
 * The handlers the live editor puts in `remarkStringifyOptionsCtx` over `@milkdown/core`'s:
 * mdast-util-to-markdown's own text handler, which the headless engine's writer has already, and
 * `attentionHandlers`.
 */
export const liveInlineHandlers = { text: defaultHandlers.text, ...attentionHandlers };
