/**
 * The Markdown writer's handling of the marks it writes as a `<span>` around their words: Proof's
 * five marks (authorship, flag, approval, comment, suggestion), written by `proofMarkHandler` in
 * place of the fork's, and Dispatch's ask, which `src/dispatch-marks.ts` writes through
 * `writeSpanMark`.
 *
 * The fork's handler (`proofMarkHandler` in proof-sdk's `src/formats/remark-proof-marks.ts`) and
 * the ask's renderer write the span's content with an inline renderer of their own. It writes a
 * text node as it is: `**Zed**` under the authorship mark was written as `<span …>**Zed**</span>`,
 * and both readers read bold `Zed`. It writes each mark inside the span its own way too: it drops
 * a link's title, breaks a link whose address holds a space or `)`, and loses a code span's edge
 * spaces.
 *
 * `writeSpanMark` keeps the tags those renderers write and writes the content through the
 * writer's own phrasing (`containerPhrasing`), with the characters around the span. The content,
 * its text and each mark in it, takes the bytes the same content takes without the mark, with one
 * exception: the closing tag is part of the line too, so a trailing backslash that would escape
 * its `<` is written escaped.
 */

import type { Info, State } from "mdast-util-to-markdown";
import {
  proofMarkHandler as forkProofMarkHandler,
  type MdastNode,
  type ProofMarkNode,
} from "proof-sdk-upstream/src/formats/remark-proof-marks";

const CLOSE = "</span>";

/** Whether `written`, up to its code unit `end`, ends in a backslash that escapes the character
 *  after it: an odd run. */
export function endsInAnEscape(written: string, end = written.length): boolean {
  let at = end;
  while (at > 0 && written.charCodeAt(at - 1) === 92 /* \ */) at--;
  return (end - at) % 2 === 1;
}

/**
 * Writes a mark that the Markdown writer writes as a span around `node`'s children. `emptySpan` is
 * what the mark's own renderer writes for it with no children: its opening tag, then `</span>`.
 *
 * A trailing backslash that escapes the character after the words gets one more backslash. Those
 * are the bytes the words would take if written with `<` after them: only a text can end in a
 * backslash, and only the escape of its last character reads the character after it. Appending
 * the backslash, rather than writing the words again, writes each nested span once.
 *
 * An emphasis or strong that ends the words may ask the writer to encode the character after it.
 * That character follows `</span>`, and `containerPhrasing` drops the request: it takes each
 * child's request as soon as the child is written, for the next child's first character, and the
 * last child has no next child.
 */
export function writeSpanMark(
  emptySpan: string,
  node: { readonly children?: readonly unknown[] },
  state: State,
  info: Info
): string {
  if (!emptySpan.endsWith(CLOSE)) {
    throw new Error(`the mark's renderer wrote ${JSON.stringify(emptySpan)}, not a span`);
  }
  const tracker = state.createTracker(info);
  const opened = tracker.move(emptySpan.slice(0, -CLOSE.length));
  let words = state.containerPhrasing(node as never, {
    ...tracker.current(),
    before: info.before,
    after: info.after,
  });
  if (endsInAnEscape(words)) words += "\\";
  return opened + tracker.move(words) + tracker.move(CLOSE);
}

/** A span mark's writing starts with its opening tag's `<`. `containerPhrasing` peeks it to know
 *  the character after the node before it; without a peek it would write the whole span, and a
 *  chain of nested spans, twice at each level. */
export function spanMarkPeek(): string {
  return "<";
}

/**
 * `nodes` with each ask among them, or inside them down to the next Proof mark, replaced by the
 * ask's own children; the same array where they hold no ask. The fork's inline renderer writes an
 * ask inside a Proof mark as its words alone, without the ask's span, and so does this writer.
 */
function withoutAsks(nodes: MdastNode[]): MdastNode[] {
  let rebuilt: MdastNode[] | undefined;
  for (let index = 0; index < nodes.length; index++) {
    const node = nodes[index];
    if (node.type === "dispatchMark") {
      rebuilt ??= nodes.slice(0, index);
      for (const word of withoutAsks(node.children ?? [])) rebuilt.push(word);
      continue;
    }
    let kept = node;
    if (node.type !== "proofMark" && node.children) {
      const children = withoutAsks(node.children);
      if (children !== node.children) {
        kept = { ...node, children };
        rebuilt ??= nodes.slice(0, index);
      }
    }
    rebuilt?.push(kept);
  }
  return rebuilt ?? nodes;
}

/** remark-stringify `proofMark` handler. */
export function proofMarkHandler(
  node: ProofMarkNode,
  _parent: unknown,
  state: State,
  info: Info
): string {
  const emptySpan = forkProofMarkHandler.call(undefined, { ...node, children: [] });
  const children = node.children ?? [];
  const words = withoutAsks(children);
  const written = words === children ? node : { ...node, children: words };
  return writeSpanMark(emptySpan, written, state, info);
}
proofMarkHandler.peek = spanMarkPeek;
