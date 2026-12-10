/**
 * Where Go's reading of a task item's first paragraph starts its later lines. Go reads that
 * paragraph's first line from the checkbox, so the line under a checkbox that ends its line is a
 * later line of the paragraph (./paragraph-later-lines judges it as one), while text on the
 * checkbox's own line is the paragraph's first line.
 *
 * The helper reads the source's LF view (./line-feeds), as the server's write path reads the
 * text, so an LF alone ends a line. The tree's offsets count into the source remark parsed:
 * `taskContinuationLine` converts the paragraph's start with the view's `at`, and its result
 * counts into the view's text. It reads the rest of the checkbox's line, not a document prefix.
 */

import type { LineFeedText } from "./line-feeds.js";

/** The line under the checkbox starts here, or the paragraph's first line is the checkbox's.
 *  The task-list extension moves the start past one source character of its first text when
 *  content remains. A start just after `] ` or `]\t` is on the checkbox's line. One just after an
 *  LF is on the next line.
 *  One trailing space or a tab before an LF is a line suffix, so the start moves past that LF.
 *  Before a hard break (two or more trailing spaces), or where no text remains (as before `**b**`),
 *  the start stays at `[`. Only a blank rest of that checkbox's line then leads to the line under it. */
function lineUnderCheckbox(text: string, paragraphStart: number): number | undefined {
  const before = text[paragraphStart - 1];
  if (text[paragraphStart - 2] === "]" && (before === " " || before === "\t")) {
    return undefined;
  }
  if (before === "\n") return paragraphStart;
  let offset = paragraphStart;
  if (text[offset] === "[" && text[offset + 2] === "]") offset += 3;
  while (text[offset] === " " || text[offset] === "\t") offset++;
  return text[offset] === "\n" ? offset + 1 : undefined;
}

/** The offset in `source.text` where the line under a task item's checkbox starts, given the
 *  tree's offset of the item's first paragraph. That line is the paragraph's first line, or its
 *  second where the paragraph starts at the checkbox. An undefined result means the paragraph's
 *  first line is the checkbox's, which Go reads from the checkbox rather than its text. */
export function taskContinuationLine(
  source: LineFeedText,
  paragraphStart: number
): number | undefined {
  return lineUnderCheckbox(source.text, source.at(paragraphStart));
}
