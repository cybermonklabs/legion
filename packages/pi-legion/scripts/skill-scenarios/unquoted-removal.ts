import type { ParsedText } from "./dispatch-blocks";
import { goQuote, isJson, type Json, text } from "./replay-values";
import { NotAnswered, refusal } from "./write-route";

const LIST_MARKER = /^\s*(?:[-*+]|\d+[.)])\s/;
const TYPED_BLOCK = /^\s*:::+\s*[a-z]/;

export const READ_BEFORE_REMOVING =
  "Read the document with dispatch doc-read or GET /api/v2/artifacts/{id}?include=text, check what the " +
  "operation removes, and send the edit again with the document token of that read in precondition.document. " +
  "Or send in precondition.blocks the token of each block that the edit names, removes, rewrites or quotes text in, " +
  "once you have looked at that block's present text. GET /api/v2/artifacts/{id}?include=text,blocks gives the text " +
  "and these tokens in one read. dispatch doc-read --blocks gives the tokens with only the opening words of each " +
  "block, so run it first and dispatch doc-read, which gives the text, after it.";

function holdsToken(precondition: unknown): boolean {
  if (!isJson(precondition)) return false;
  return (
    text(precondition.document) !== undefined ||
    (Array.isArray(precondition.blocks) && precondition.blocks.length > 0)
  );
}

export function refuseUnquotedRemoval(input: Json, live: ParsedText): void {
  if (holdsToken(input.precondition) || !Array.isArray(input.ops)) return;
  const typed = live.blocks.filter((block) => TYPED_BLOCK.test(block.markdown));
  for (const [index, op] of input.ops.filter(isJson).entries()) {
    const block = text(op.block) ?? "";
    const find = text(op.find) ?? "";
    const needsToken = (removes: string) =>
      refusal(
        428,
        "EDIT_PRECONDITION_REQUIRED",
        `operation ${index}: ${removes}, so it needs the token of a read. Nothing was written. ${READ_BEFORE_REMOVING}`
      );
    const untold = (question: string) =>
      new NotAnswered(
        `operation ${index} of an edit without a token: the stand-in does not tell ${question}`
      );
    if (op.op === "delete" && block !== "")
      throw needsToken(`a delete of block ${goQuote(block)} removes all that the block holds`);
    if (op.op === "delete" && LIST_MARKER.test(find))
      throw untold("whether its quote picks a list item by its marker");
    if (op.op === "retype" && typed.some(({ id }) => id === block))
      throw needsToken(
        `a retype of block ${goQuote(block)} removes each attribute that it does not carry`
      );
    if (
      op.op === "replace" &&
      TYPED_BLOCK.test(text(op.with) ?? "") &&
      typed.some(({ markdown }) => markdown.includes(find))
    )
      throw untold("whether it rewrites the typed block around its quote");
  }
}
