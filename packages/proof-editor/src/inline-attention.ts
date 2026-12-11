/**
 * The Markdown writers' handlers for text and for the three marks written as a delimiter run
 * around their words: strong (`**`), emphasis (`*`) and strikethrough (`~~`).
 *
 * A delimiter run opens or closes a mark only where CommonMark's flanking rules let it, and that
 * turns on the characters on either side of it: `see a**!Zed** here` opens no strong, because
 * its `**` stands between a letter and punctuation, and `** text**` opens none where the words
 * start with a tab (U+0009), a no-break space (U+00A0), an ideographic space (U+3000) or a
 * byte-order mark (U+FEFF), which the readers take for whitespace. mdast-util-to-markdown's own
 * strong and emphasis handlers allow for that: a character beside a run that would keep it from
 * opening or closing is written as a character reference, which the flanking rules read as
 * punctuation (`see &#x61;**!Zed** here`, `**&#xA0;text**`). Its text handler writes a space a
 * reader trims, at the start of a paragraph or the end of one, as `&#x20;`.
 *
 * `@milkdown/core` registers text, strong and emphasis handlers of its own in the live editor's
 * `remarkStringifyOptionsCtx`, which do none of this: its text handler writes a text that ends in
 * whitespace as it is, and its strong and emphasis handlers put the run beside whatever stands
 * there. So the live editor wrote each of the shapes above as Markdown that reads back without
 * the mark, or without the spaces. `liveInlineHandlers` gives the live editor
 * mdast-util-to-markdown's own three in their place.
 *
 * mdast-util-gfm-strikethrough's handler writes `~~` with no such rule, in both writers, so it
 * wrote `~~` beside a no-break space as well. `strikethroughHandler` extends the strong handler's
 * rule to it: GFM's tildes open and close by the same flanking rules as an asterisk.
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
const BOTH: EncodeSides = { inside: true, outside: true };

/** How micromark's flanking rules see a code unit beside a delimiter run: whitespace,
 *  punctuation, or neither, as `classifyCharacter` (micromark-util-classify-character), which
 *  mdast-util-to-markdown's own rule calls, sorts it. */
function kindOf(code: number): "whitespace" | "punctuation" | "other" {
  if (markdownLineEndingOrSpace(code) || unicodeWhitespace(code)) return "whitespace";
  return unicodePunctuation(code) ? "punctuation" : "other";
}

/**
 * Which characters beside a run of `*` or `~` keep it from opening or closing, and are written as
 * references: the rule of mdast-util-to-markdown's `encodeInfo` (`lib/util/encode-info.js`) for
 * a marker other than `_`, which the package does not export. `outside` and `inside` are the code
 * units on either side of the run.
 *
 * - Whitespace inside keeps any run from forming: it is written as a reference, and so is a
 *   letter or whitespace outside, which would then stand beside punctuation.
 * - Punctuation inside forms only with whitespace or punctuation outside, so a letter outside is
 *   written as a reference.
 * - Anything else inside forms whatever stands outside.
 */
function encodeSides(outside: number, inside: number): EncodeSides {
  const outsideKind = kindOf(outside);
  const insideKind = kindOf(inside);
  if (insideKind === "whitespace") {
    return outsideKind === "punctuation" ? { inside: true, outside: false } : BOTH;
  }
  if (insideKind === "punctuation" && outsideKind === "other") {
    return { inside: false, outside: true };
  }
  return NEITHER;
}

/** `code` as the hexadecimal character reference mdast-util-to-markdown writes. */
export function characterReference(code: number): string {
  return `&#x${code.toString(16).toUpperCase()};`;
}

/**
 * The strikethrough writer: mdast-util-gfm-strikethrough's, which writes `~~` around the words
 * through the writer's own phrasing, with the strong handler's rule at both runs. A character
 * inside a run that keeps it from forming is written as a reference here; one outside it is
 * written so by the phrasing around the mark, which reads `attentionEncodeSurroundingInfo`.
 */
export function strikethroughHandler(
  node: Parameters<Handle>[0],
  _parent: Parameters<Handle>[1],
  state: State,
  info: Info
): string {
  const tracker = state.createTracker(info);
  const exit = state.enter("strikethrough");
  const before = tracker.move("~~");
  let between = tracker.move(
    state.containerPhrasing(node, { ...tracker.current(), before, after: "~" })
  );
  const head = between.charCodeAt(0);
  const open = encodeSides(info.before.charCodeAt(info.before.length - 1), head);
  if (open.inside) between = characterReference(head) + between.slice(1);
  const tail = between.charCodeAt(between.length - 1);
  const close = encodeSides(info.after.charCodeAt(0), tail);
  if (close.inside) between = between.slice(0, -1) + characterReference(tail);
  const after = tracker.move("~~");
  exit();
  state.attentionEncodeSurroundingInfo = { after: close.outside, before: open.outside };
  return before + between + after;
}
/** A strikethrough's first character, which the phrasing before it peeks at. */
strikethroughHandler.peek = (): string => "~";

/**
 * The handlers the live editor puts in `remarkStringifyOptionsCtx` over `@milkdown/core`'s:
 * mdast-util-to-markdown's own text, strong and emphasis handlers, which the headless engine's
 * writer has already, and the strikethrough handler above.
 */
export const liveInlineHandlers = {
  text: defaultHandlers.text,
  strong: defaultHandlers.strong,
  emphasis: defaultHandlers.emphasis,
  delete: strikethroughHandler,
};
