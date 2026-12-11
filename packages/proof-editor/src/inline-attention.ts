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
 * `__Zed__**More**`, which reads back, where one marker for both would write `**Zed****More**`. A
 * run of `_` opens and closes by a stricter rule than `*` (`underscoreForms`): never between two
 * letters, and a `_` beside it joins it, so `a_b_c` and `__Zed___More_` read as text. So a mark
 * held with `_` whose runs cannot open or close where they stand is written with `*`, unless a
 * mark of its own kind whose marker is `*` stands right beside it among its parent's children:
 * the two runs of `*` would join into one that misreads, as `*Zed**More*` reads as one emphasis
 * over `Zed**More`. There the mark keeps `_`, and each character beside it that keeps a run of `_`
 * from opening or closing is written as a reference, by `encodeInfo`'s rule for `_`
 * (`sidesUnder`), as in `*Zed*_More_&#x78;`. The nodes beside the mark decide this, not the
 * characters written there: beside a mark of another kind written with `*`, or a text that ends
 * in `*`, a run of `*` reads back, as `**Zed***More*` and `a\**b*c` do.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";
import { decodeNumericCharacterReference } from "micromark-util-decode-numeric-character-reference";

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
 *  (`sidesUnder`), save a line ending outside, beside which the run forms as it is, and save a
 *  character whose reference a reader decodes as U+FFFD (`decodesAsReplacement`). The line feed
 *  and carriage return are tested as code points: micromark-util-character's
 *  `markdownLineEnding` takes micromark's own codes for them. */
function encodeSides(outside: number, inside: number, marker: string): EncodeSides {
  const engine = sidesUnder(engineKind(outside), engineKind(inside), marker);
  const goldmark = sidesUnder(goldmarkKind(outside), goldmarkKind(inside), marker);
  const encodeInside = engine.inside || goldmark.inside;
  if (encodeInside && decodesAsReplacement(inside)) return NEITHER;
  return {
    inside: encodeInside,
    outside:
      (engine.outside || goldmark.outside) &&
      outside !== 10 &&
      outside !== 13 &&
      !decodesAsReplacement(outside),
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
  /** The marker the writer prefers for the mark, which the phrasing before the mark peeks at
   *  too. */
  readonly marker: Handle;
}

/** Whether a run of `_` with `before` and `after` the characters on either side of it can open
 *  (`side` "open") or close, as both readers classify the two characters, by CommonMark's rule for
 *  `_`: it opens only where it is left-flanking and is either not right-flanking or after
 *  punctuation, and closes only where it is right-flanking and is either not left-flanking or
 *  before punctuation, so never between two letters. A paragraph's edge (NaN) is whitespace to the
 *  rule. A `_` on either side joins the run into a longer one, so the run stands beside none. */
function underscoreForms(before: number, after: number, side: "open" | "close"): boolean {
  if (before === 0x5f || after === 0x5f) return false;
  return [engineKind, goldmarkKind].every((kindOf) => {
    const prior = Number.isNaN(before) ? "whitespace" : kindOf(before);
    const next = Number.isNaN(after) ? "whitespace" : kindOf(after);
    const leftFlanking = next !== "whitespace" && (next !== "punctuation" || prior !== "other");
    const rightFlanking = prior !== "whitespace" && (prior !== "punctuation" || next !== "other");
    return side === "open"
      ? leftFlanking && (!rightFlanking || prior === "punctuation")
      : rightFlanking && (!leftFlanking || next === "punctuation");
  });
}

/** Whether a mark of `node`'s own type whose marker is `*` stands right before or right after
 *  `node` among `parent`'s children, where its run of `*` would join a run of `*` of `node`'s into
 *  one. `node`'s index is the top of `state.indexStack`, where `containerPhrasing` keeps the index
 *  of the child it writes, else found by search. */
function touchesStarredTwin(
  node: Parameters<Handle>[0],
  parent: Parameters<Handle>[1],
  state: State,
  info: Info,
  marker: Handle
): boolean {
  if (parent === undefined) return false;
  const siblings = parent.children;
  const top = state.indexStack[state.indexStack.length - 1] ?? -1;
  const index = siblings[top] === node ? top : (siblings as readonly unknown[]).indexOf(node);
  return (
    index >= 0 &&
    [siblings[index - 1], siblings[index + 1]].some(
      (sibling) => sibling?.type === node.type && marker(sibling, parent, state, info) === "*"
    )
  );
}

/**
 * The handler of a mark written as a delimiter run, as mdast-util-to-markdown's strong and
 * emphasis handlers (`lib/handle/strong.js`, `lib/handle/emphasis.js`) write it: the run, the
 * words through the writer's own phrasing, and the run again.
 *
 * A mark whose marker is `_` is written so where both of its runs can open and close as they
 * stand (`underscoreForms`). Otherwise it is written with `*`, which opens and closes beside more
 * characters, save where a mark of its own type whose marker is `*` touches it
 * (`touchesStarredTwin`), whose run would join a run of `*` into one: there it keeps `_`.
 *
 * A run of `*` or `~`, and a run of `_` that touches such a mark, has `encodeSides` for its marker
 * at both runs. A character inside a run that keeps it from forming is written as a reference
 * here, the whole character's where it is outside the Basic Multilingual Plane. One outside it is
 * written so by the phrasing around the mark, which reads `attentionEncodeSurroundingInfo` and
 * writes a half of a surrogate pair there, which the writer then joins into the whole character's
 * reference, or into the character itself where that reference decodes as U+FFFD
 * (./whole-character-references.ts).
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
    let char = marker(node, parent, state, info);
    let runs = written(node, state, info, char);
    if (char === "_") {
      const words = runs[1];
      if (
        underscoreForms(outsideBefore, words.codePointAt(0) ?? Number.NaN, "open") &&
        underscoreForms(lastCodePoint(words), outsideAfter, "close")
      ) {
        state.attentionEncodeSurroundingInfo = { after: false, before: false };
        return runs.join("");
      }
      if (!touchesStarredTwin(node, parent, state, info, marker)) {
        char = "*";
        runs = written(node, state, info, char);
      }
    }
    let [before, between, after] = runs;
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

/**
 * The handlers both writers install: mdast-util-to-markdown's own text handler, which the
 * headless engine's writer has already and the live editor's takes in place of
 * `@milkdown/core`'s, strong and emphasis with the marker each mark holds (`heldMarker`), and
 * strikethrough with `~~`, in place of mdast-util-gfm-strikethrough's handler.
 */
export const attentionHandlers = {
  text: defaultHandlers.text,
  strong: attentionHandler({ construct: "strong", length: 2, marker: heldMarker("strong") }),
  emphasis: attentionHandler({ construct: "emphasis", length: 1, marker: heldMarker("emphasis") }),
  delete: attentionHandler({ construct: "strikethrough", length: 2, marker: () => "~" }),
};
