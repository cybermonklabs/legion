// writers-span-marks.ts - the marks in a pmdoc document as compare-writers.ts reads them: the
// marks the Proof editor writes as a span, the nodes that carry one, copies of a document with
// them taken off, each textblock's characters with the span marks over each, and the runs of a
// mark whose edge whitespace Milkdown moves out of it.
import type * as Live from "@legion/proof-editor";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";

/** The marks the Proof editor writes as a `<span>` around their words: Proof's authorship, flag,
 *  approval, comment and suggestion, and Dispatch's ask. */
const SPAN_MARKS = new Set([
  "proofAuthored",
  "proofFlagged",
  "proofApproved",
  "proofComment",
  "proofSuggestion",
  "dispatchAsk",
]);

/** Whether `node`, or a node anywhere inside it, carries a span mark. */
export function holdsSpanMark(node: DocumentJSON): boolean {
  return (
    (node.marks ?? []).some((mark) => SPAN_MARKS.has(mark.type)) ||
    (node.content ?? []).some(holdsSpanMark)
  );
}

/** `node` with each mark that `drop` picks, given the node that carries it, taken off that node,
 *  and every other mark kept. */
function withoutMarks(
  node: DocumentJSON,
  drop: (mark: DocumentMarkJSON, carrier: DocumentJSON) => boolean
): DocumentJSON {
  const { marks, content, ...rest } = node;
  const kept = marks?.filter((mark) => !drop(mark, node)) ?? [];
  return {
    ...rest,
    ...(kept.length > 0 ? { marks: kept } : {}),
    ...(content === undefined
      ? {}
      : { content: content.map((child) => withoutMarks(child, drop)) }),
  };
}

/**
 * `node` with the span marks taken off each node that carries one, and every other mark kept. It
 * writes no span, and the head may change nothing but the words of a span and the bytes their width
 * sizes, so this copy must be written alike at base and head.
 */
export const neutralized = (node: DocumentJSON) =>
  withoutMarks(node, (mark) => SPAN_MARKS.has(mark.type));

/** A mark as one key: its type and attributes. */
const markKey = (mark: DocumentMarkJSON) => `${mark.type} ${JSON.stringify(mark.attrs ?? {})}`;

/** Each run in `node` of a mark that `picks`: the mark's key (markKey) and the inline nodes side
 *  by side in one textblock that carry it, which the writer writes as one mark, a span mark as one
 *  span. */
function markRuns(
  node: DocumentJSON,
  picks: (mark: DocumentMarkJSON) => boolean,
  runs: { key: string; nodes: Set<DocumentJSON> }[] = []
): { key: string; nodes: Set<DocumentJSON> }[] {
  const open = new Map<string, Set<DocumentJSON>>();
  for (const child of node.content ?? []) {
    const keys = new Set((child.marks ?? []).filter(picks).map(markKey));
    for (const key of open.keys()) if (!keys.has(key)) open.delete(key);
    for (const key of keys) {
      let nodes = open.get(key);
      if (nodes === undefined) {
        nodes = new Set();
        open.set(key, nodes);
        runs.push({ key, nodes });
      }
      nodes.add(child);
    }
    markRuns(child, picks, runs);
  }
  return runs;
}

/**
 * For each run of a span mark in `node` (markRuns), a copy of `node` with that mark taken off
 * that run and every other mark kept: the head writes the words of each span in the bytes it writes
 * for them in the copy without the span's own mark. A Proof mark writes an ask inside it as the
 * ask's words alone (withoutAsks, packages/proof-editor/src/proof-mark-writer.ts), so a Proof
 * mark's run has a second copy, with each ask on that run's nodes taken off them too.
 */
export function withoutEachSpanMark(node: DocumentJSON): DocumentJSON[] {
  return markRuns(node, (mark) => SPAN_MARKS.has(mark.type)).flatMap(({ key, nodes }) => {
    const own = (mark: DocumentMarkJSON, carrier: DocumentJSON) =>
      nodes.has(carrier) && markKey(mark) === key;
    const copies = [withoutMarks(node, own)];
    if (key.startsWith("proof")) {
      copies.push(
        withoutMarks(
          node,
          (mark, carrier) =>
            own(mark, carrier) || (mark.type === "dispatchAsk" && nodes.has(carrier))
        )
      );
    }
    return copies;
  });
}

/** A run of a mark whose edge whitespace Milkdown moves out of it (movedEdgeSpaces): the
 *  whitespace moved from its start and from its end, either of them empty, and the block's copy
 *  without that run's mark, as a document, its index in the list written, or its writing. */
export type MovedSpaces<Copy> = { leading: string; trailing: string; copy: Copy };

/**
 * For each run in `node` of a mark that holds words (markRuns), a node other than a text of spaces
 * or tabs alone, whose first node is a text that starts with a space or whose last node is a text
 * that ends with one: the whitespace that Milkdown's serializer moves out of the mark at each of
 * those edges, and a copy of `node` with that run's mark taken off and every other mark kept. The
 * serializer (`#moveSpaces` in @milkdown/transformer) takes all the whitespace at such an edge out
 * of the mark; the repository's patch of it leaves the spaces and tabs of a mark that holds
 * nothing else inside that mark. It writes a code mark's text as the code span's value, and moves
 * nothing out of it.
 */
export function movedEdgeSpaces(node: DocumentJSON): MovedSpaces<DocumentJSON>[] {
  return markRuns(node, (mark) => mark.type !== "inlineCode").flatMap(({ key, nodes }) => {
    const run = [...nodes];
    // A node other than a text has no text, and so no whitespace to move.
    const first = run[0].text ?? "";
    const last = run[run.length - 1].text ?? "";
    const leading = first.startsWith(" ")
      ? first.slice(0, first.length - first.trimStart().length)
      : "";
    const trailing = last.endsWith(" ") ? last.slice(last.trimEnd().length) : "";
    const holdsWords = run.some(
      (child) => child.type !== "text" || !/^[ \t]+$/.test(child.text ?? "")
    );
    if (!holdsWords || (leading === "" && trailing === "")) return [];
    const own = (mark: DocumentMarkJSON, carrier: DocumentJSON) =>
      nodes.has(carrier) && markKey(mark) === key;
    return [{ leading, trailing, copy: withoutMarks(node, own) }];
  });
}

/** A character of a textblock: the span marks over it, each its type and attributes, and every
 *  mark over it as one key. An inline node other than text is one character. */
type Character = { char: string; spans: string[]; marks: string };

/** Each textblock of `doc`, in order, as its characters. */
export function characters(doc: Live.ProseMirrorNode): Character[][] {
  const blocks: Character[][] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    const block: Character[] = [];
    node.forEach((inline) => {
      const keys = inline.marks.map((mark) => `${mark.type.name} ${JSON.stringify(mark.attrs)}`);
      const spans = keys.filter((_, index) => SPAN_MARKS.has(inline.marks[index].type.name));
      for (const char of inline.isText ? (inline.text ?? "") : "\ufffc") {
        block.push({ char, spans, marks: keys.join("\n") });
      }
    });
    blocks.push(block);
    return false;
  });
  return blocks;
}

/** The characters of `source` and `read` that their longest common subsequence pairs, as pairs of
 *  indices; the characters before the first difference and after the last are paired as they
 *  stand. */
function paired(source: Character[], read: Character[]): [number, number][] {
  let start = 0;
  while (start < source.length && start < read.length && source[start].char === read[start].char)
    start++;
  let end = 0;
  while (
    end < source.length - start &&
    end < read.length - start &&
    source[source.length - 1 - end].char === read[read.length - 1 - end].char
  )
    end++;
  const pairs: [number, number][] = [];
  for (let at = 0; at < start; at++) pairs.push([at, at]);
  // longest[i * width + j]: the longest common subsequence of the differing middles from i and j.
  const rows = source.length - start - end;
  const width = read.length - start - end + 1;
  const longest = new Int32Array((rows + 1) * width);
  const same = (i: number, j: number) => source[start + i].char === read[start + j].char;
  for (let i = rows - 1; i >= 0; i--) {
    for (let j = width - 2; j >= 0; j--) {
      longest[i * width + j] = same(i, j)
        ? longest[(i + 1) * width + j + 1] + 1
        : Math.max(longest[(i + 1) * width + j], longest[i * width + j + 1]);
    }
  }
  for (let i = 0, j = 0; i < rows && j < width - 1; ) {
    if (same(i, j)) pairs.push([start + i++, start + j++]);
    else if (longest[(i + 1) * width + j] >= longest[i * width + j + 1]) i++;
    else j++;
  }
  for (let back = end; back > 0; back--) pairs.push([source.length - back, read.length - back]);
  return pairs;
}

/**
 * Whether `read`, the textblocks of the head's writing of a block as the head's reader reads it,
 * holds each span mark over the characters over which `source`, the block's own textblocks, holds
 * it, so that no span was added, dropped or moved over other words, whatever bytes the words
 * around and inside the spans take. Each textblock's characters are paired by `paired`: one that a
 * lossy writing outside this comparison drops or adds pairs with none and is not compared. A
 * paired character carries no span mark that the source does not, and carries each one the source
 * does but in two writings of the same source that move no span over words: whitespace that
 * Milkdown's serializer moves out of a mark where the marks over the text change, which is
 * whitespace whose run holds or touches such a change or the textblock's edge; and an ask inside
 * a Proof mark, written as its words alone (proofMarkHandler,
 * packages/proof-editor/src/proof-mark-writer.ts), whose characters keep the Proof mark.
 */
export function spansKept(source: Character[][], read: Character[][]): boolean {
  if (source.length !== read.length) return false;
  return source.every((block, index) => {
    const movable = block.map(() => false);
    for (let from = 0; from < block.length; ) {
      let to = from;
      while (to < block.length && /\s/u.test(block[to].char)) to++;
      const edge = (at: number) =>
        at === 0 || at === block.length || block[at - 1].marks !== block[at].marks;
      let touches = false;
      for (let at = from; at <= to && !touches; at++) touches = edge(at);
      if (to > from && touches) movable.fill(true, from, to);
      from = Math.max(to, from + 1);
    }
    return paired(block, read[index]).every(([from, to]) => {
      const had = block[from].spans;
      const has = read[index][to].spans;
      if (has.some((span) => !had.includes(span))) return false;
      const inProof = has.some((span) => span.startsWith("proof"));
      return had.every(
        (span) =>
          has.includes(span) || movable[from] || (inProof && span.startsWith("dispatchAsk "))
      );
    });
  });
}
