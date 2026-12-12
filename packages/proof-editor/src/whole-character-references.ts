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
 * decode as U+FFFD and whose other half stands alone, which loses the letter. Where such a
 * character stands alone between two runs that both ask for it, it would write both halves as
 * references, `**a!**&#xD834;&#xDD1E;**!b**`; the run after it asks for nothing there where the run
 * before it asked for the high half (`highHalfAskedFor`, ./inline-attention.ts), so it writes
 * `**a!**&#xD834;\uDD1E**!b**`, one half as a reference at most.
 *
 * `joinSplitReferences` (./inline-attention.ts) writes each such pair, one half as it is and the
 * other as the reference `containerPhrasing` writes (`&#x` and the unit in upper-case
 * hexadecimal), as the reference of the whole character, which the flanking rules read as
 * punctuation just as they read the half's. Where the readers decode the whole character's
 * reference as U+FFFD too, as they do a noncharacter's such as U+1FFFE's
 * (`decodesAsReplacement`), it writes the pair as the character itself: the run beside it may then
 * read as literal delimiters, but the text keeps the character. No text the writer writes holds
 * either form otherwise, since each holds one half of a pair alone, which no text of a document
 * holds. Both halves written as references, which text the writer writes without escaping its `&`
 * may hold, as a code span, a link's destination or raw HTML may, are neither form, and stay as
 * they are. A mark's handler joins the pairs of its own words before it judges its runs beside
 * them; this pass joins the rest, which stand outside every mark.
 *
 * Writer only: it wraps the compiler remark-stringify sets, which a parse never runs, so it cannot
 * change what a document reads as. `serializeProcessor` in `./lib-headless` installs it after
 * remark-stringify, and `src/lib.ts` registers it in the live editor's `remarkCtx`, which holds
 * remark-stringify before every remark plugin.
 */

import { $remark } from "@milkdown/kit/utils";
import type { Processor } from "unified";
import { joinSplitReferences } from "./inline-attention.js";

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
