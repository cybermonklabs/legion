/**
 * The one fence rule every reader of this directory that reads markdown itself uses (`fenceOpener`,
 * `closesFence`): the stage's rule bet-992 (bet-992.ts), the scorer's task blocks (owner-walk.ts),
 * and the block-pointer check's reading of a text the case's parser does not read
 * (block-pointers.ts). How Dispatch reads a document's blocks, and refuses or edits its text, is
 * Dispatch's own parser's (dispatch-blocks.ts).
 */

/** The fence that opens a fenced code block, as CommonMark reads one: at most 3 spaces of
 *  indentation, then 3 or more backticks or tildes. A line indented 4 spaces or more is indented
 *  code, and opens no fence. */
const OPENING_FENCE = /^ {0,3}(`{3,}|~{3,})/;

/** The run of backticks or tildes that opens a fenced code block on `line` (OPENING_FENCE), or
 *  undefined for a line that opens none. */
export function fenceOpener(line: string): string | undefined {
  return OPENING_FENCE.exec(line)?.[1];
}

/** Whether `line` closes the fenced code block that `opener` opened, as CommonMark reads a closing
 *  fence: at most 3 spaces of indentation, at least as many of the opener's character, and
 *  nothing after them but white space. */
export function closesFence(line: string, opener: string): boolean {
  const fence = OPENING_FENCE.exec(line);
  const run = fence?.[1];
  return (
    fence !== null &&
    run !== undefined &&
    run[0] === opener[0] &&
    run.length >= opener.length &&
    line.slice(fence[0].length).trim() === ""
  );
}
