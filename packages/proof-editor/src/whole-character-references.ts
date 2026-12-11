/**
 * Writes a character outside the Basic Multilingual Plane that the Markdown writer writes as a
 * character reference as one reference of the whole character, in both the live editor's writer and
 * the headless engine's.
 *
 * A strong, emphasis or strikethrough run asks the writer to write the character right before or
 * right after it as a character reference where that character would keep the run from opening or
 * closing (`attentionEncodeSurroundingInfo`, ./inline-attention.ts). mdast-util-to-markdown's
 * `containerPhrasing` takes that character as one UTF-16 code unit: before the run, the last unit
 * the node before it wrote, and after it, the first unit the node after it writes. Where the
 * character is a letter outside that plane, such as U+10400, the unit is one half of its surrogate
 * pair, so `containerPhrasing` writes `A\uD801&#xDC00;**&#xA0;text**`, whose reference both readers
 * decode as U+FFFD and whose other half stands alone, which loses the letter.
 *
 * `joinSplitReferences` writes each such pair, one half as it is and the other as the reference
 * `containerPhrasing` writes (`&#x` and the unit in upper-case hexadecimal), as the reference of
 * the whole character, which the flanking rules read as punctuation just as they read the half's.
 * Where the readers decode the whole character's reference as U+FFFD too, as they do a
 * noncharacter's such as U+1FFFE's (`decodesAsReplacement`), it writes the pair as the character
 * itself: the run beside it may then read as literal delimiters, but the text keeps the character.
 * No text the writer writes holds such a pair otherwise: it escapes every `&` of text that opens a
 * reference (`\&#x…`), and a surrogate's half alone is no character a document holds.
 *
 * Writer only: it wraps the compiler remark-stringify sets, which a parse never runs, so it cannot
 * change what a document reads as. `serializeProcessor` in `./lib-headless` installs it after
 * remark-stringify, and `src/lib.ts` registers it in the live editor's `remarkCtx`, which holds
 * remark-stringify before every remark plugin.
 */

import { $remark } from "@milkdown/kit/utils";
import type { Processor } from "unified";
import { characterReference, decodesAsReplacement } from "./inline-attention.js";

/** A high surrogate written as it is and its low surrogate written as `containerPhrasing`'s
 *  reference, or the other way round. */
const SPLIT_PAIR =
  /([\uD800-\uDBFF])&#x(D[C-F][0-9A-F]{2});|&#x(D[89AB][0-9A-F]{2});([\uDC00-\uDFFF])/g;

/** `markdown` with each surrogate pair one half of which is written as a reference written as the
 *  reference of its whole character, or as the character itself where the readers decode that
 *  reference as U+FFFD. */
function joinSplitReferences(markdown: string): string {
  return markdown.replace(
    SPLIT_PAIR,
    (_pair, high: string | undefined, lowHex: string, highHex: string, low: string) => {
      const highUnit = high === undefined ? Number.parseInt(highHex, 16) : high.charCodeAt(0);
      const lowUnit = high === undefined ? low.charCodeAt(0) : Number.parseInt(lowHex, 16);
      const point = (highUnit - 0xd800) * 0x400 + (lowUnit - 0xdc00) + 0x10000;
      return decodesAsReplacement(point) ? String.fromCodePoint(point) : characterReference(point);
    }
  );
}

/** unified plugin, used after remark-stringify: the writer it set writes each split pair as one
 *  reference (`joinSplitReferences`). */
export function remarkWholeCharacterReferences(this: Processor): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkWholeCharacterReferences wraps the compiler remark-stringify sets");
  }
  this.compiler = (tree, file) => joinSplitReferences(String(compile(tree, file)));
}

/** The plugin as a Milkdown plugin, for the live editor's `remarkCtx`. */
export const wholeCharacterReferencesPlugin = $remark(
  "wholeCharacterReferences",
  () => remarkWholeCharacterReferences
);
