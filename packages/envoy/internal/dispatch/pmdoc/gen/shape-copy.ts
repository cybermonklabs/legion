// The shapes whose writing compare-writers.ts lets the head change, which its header defines, and
// withoutShapes, a document's copy with them taken out. They stand apart from compare-writers.ts,
// which runs its whole comparison when imported, so that shape-copy.test.ts can import them. So do
// tight and emptied, which both apply to a document the headless engine reads, to make the trees
// the live editor leaves.
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/document-json";

/** The shapes whose writing the head may change, in the order a class names them. */
export const shapes = [
  "empty-first-paragraph",
  "quote-line",
  "end-break",
  "space-only-text",
  "block-after-empty-item",
  "block-after-a-container",
] as const;
export type Shape = (typeof shapes)[number];

const isList = (node: DocumentJSON | undefined) =>
  node?.type === "bullet_list" || node?.type === "ordered_list";

/** `node` holding `content`, and no content at all where that is empty, as Node.toJSON writes a
 *  node with no children. */
function withContent(node: DocumentJSON, content: readonly DocumentJSON[]): DocumentJSON {
  const { content: _, ...rest } = node;
  return content.length > 0 ? { ...rest, content } : rest;
}

/** `node` with `rewrite` made of each node in it, each node's children before it; `quoted` is
 *  whether a quote stands around the node. */
function rewriteTree(
  node: DocumentJSON,
  rewrite: (node: DocumentJSON, quoted: boolean) => DocumentJSON,
  quoted = false
): DocumentJSON {
  const inner = quoted || node.type === "blockquote";
  const content = node.content?.map((child) => rewriteTree(child, rewrite, inner));
  return rewrite(content === undefined ? node : { ...node, content }, quoted);
}

/** Whether `block` ends in a paragraph that holds something, directly or in a quote or a list it
 *  ends in, which a line of text right after it would continue: blockEndsInParagraph in Go's
 *  render_list_spacing.go. */
function endsInParagraph(block: DocumentJSON | undefined): boolean {
  if (isList(block)) return endsInParagraph(block?.content?.at(-1)?.content?.at(-1));
  if (block?.type === "blockquote") return endsInParagraph(block.content?.at(-1));
  return block?.type === "paragraph" && Boolean(block.content?.length);
}

/** Whether `blocks[index]`, a block of a list item, is a container that another block of the item
 *  follows: a table, or a quote or a list that ends in a paragraph holding something. A list that
 *  a list follows, past any empty paragraphs, is none. Go writes a list with its kind's other
 *  marker where the last block before it, empty paragraphs skipped, is a list of that kind
 *  (otherListMarkers in Go's render.go), and a code block put between the two lists
 *  (withoutShapes) would drop that marker, which the copy must keep. So the copy leaves the lines
 *  between two such lists as they stand, and a head that changes them is named. Where no empty
 *  paragraph stands between them, none of the three writers puts the shape's blank line there: a
 *  list opens on the line after a container whatever its first item holds (opensAfterBlock in
 *  Go's render_list_spacing.go, opensAfterContainer in the Proof editor's
 *  empty-list-paragraph.ts, which its headless and live writers share). */
function isContainerBeforeBlock(blocks: readonly DocumentJSON[], index: number): boolean {
  const block = blocks[index];
  if (index === blocks.length - 1) return false;
  const next = blocks
    .slice(index + 1)
    .find((later) => later.type !== "paragraph" || Boolean(later.content?.length));
  if (isList(block) && isList(next)) return false;
  return (
    block.type === "table" ||
    ((block.type === "blockquote" || isList(block)) && endsInParagraph(block))
  );
}

const afterContainer: DocumentJSON = {
  type: "code_block",
  attrs: { language: null },
  content: [{ type: "text", text: "neutral" }],
};

/** Whether `block` is a list whose last item holds only an empty paragraph: endsInEmptyItem in Go's
 *  render_list_spacing.go. */
function endsInEmptyItem(block: DocumentJSON): boolean {
  const last = isList(block) ? block.content?.at(-1)?.content : undefined;
  return last?.length === 1 && last[0]?.type === "paragraph" && !last[0].content?.length;
}

const trailingLineFeed = /\n\s*$/u;

/** Whether `node` carries a mark of `mark`'s type and attributes. */
const carriesMark = (node: DocumentJSON, mark: DocumentMarkJSON) =>
  node.marks?.some(
    (candidate) =>
      candidate.type === mark.type && JSON.stringify(candidate.attrs) === JSON.stringify(mark.attrs)
  );

/** The first and last nodes of `mark`'s run around `children[index]`, including nested marks. */
function markRunAt(
  children: readonly DocumentJSON[],
  index: number,
  mark: DocumentMarkJSON
): { first: number; last: number } {
  let first = index;
  while (first > 0 && carriesMark(children[first - 1], mark)) first--;
  let last = index;
  while (last < children.length - 1 && carriesMark(children[last + 1], mark)) last++;
  return { first, last };
}

/** Neutralize space-only texts in a paragraph or heading: a whole mark's run, a run's first or
 *  last node beside a node carrying a mark it lacks, a textblock's edge or after a hard break, or
 *  a task's entire first paragraph. Runs include adjacent nodes with nested marks. A space
 *  between words inside all its marks' runs is not at a run edge and stays unchanged. */
function neutralizeSpaces(node: DocumentJSON, found: Set<Shape>, taskWords = false): DocumentJSON {
  const children = node.content;
  if (!children) return node;
  const textblock = node.type === "paragraph" || node.type === "heading";
  const task = node.type === "list_item" && typeof node.attrs?.checked === "boolean";
  const spaceOnly = (child: DocumentJSON) =>
    child.type === "text" && /^[ \t]+$/.test(child.text ?? "");
  const wholeTaskText = taskWords && children.every(spaceOnly);
  const content = children.map((child, index) => {
    if (textblock && spaceOnly(child)) {
      const marks = child.marks ?? [];
      const runs = marks.map((mark) => markRunAt(children, index, mark));
      const wholeMark = runs.some(({ first, last }) =>
        children.slice(first, last + 1).every(spaceOnly)
      );
      const besideAnotherMark =
        runs.some(({ first, last }) => first === index || last === index) &&
        [children[index - 1], children[index + 1]].some((beside) =>
          beside?.marks?.some((mark) => !carriesMark(child, mark))
        );
      if (
        wholeMark ||
        besideAnotherMark ||
        wholeTaskText ||
        index === 0 ||
        index === children.length - 1 ||
        children[index - 1].type === "hardbreak"
      ) {
        found.add("space-only-text");
        return { ...child, text: "neutral" };
      }
    }
    return neutralizeSpaces(child, found, task && index === 0);
  });
  return { ...node, content };
}

/**
 * `doc` with every shape taken out, and the shapes it holds, in their order. The head may change
 * how the shapes are written, so the rest of the document, written in this copy, must not change:
 * a block whose copy changes is of no shapes' class, though it holds a shape.
 *
 * The passes, in order: each qualifying text of spaces or tabs alone is replaced by the word
 * `neutral`, keeping its marks; each final run of hard breaks and each quote line's whitespace,
 * line feed included, is taken off (its text dropped where nothing is left); each empty first
 * paragraph is given `neutral`, a task's among them; each empty item that ends a list before
 * another block is given that word too; and a code block holding `neutral` is put after each
 * container that another block of its item follows (isContainerBeforeBlock). A writer puts a blank
 * line after a container where the next line would read as more of the container's paragraph or
 * table, and a code block's first line never would, so each writer writes the lines between the
 * container and that block alike at base and head. The item keeps its own spacing, so a blank line
 * put in or taken out between two of its other blocks changes the copy.
 *
 * A document holds the shapes these passes find in the tree the earlier passes left: a first
 * paragraph of hard breaks alone becomes an empty first paragraph, and a list whose empty last item
 * is given words ends in a paragraph holding something, so the block after it is a block after a
 * container, unless a list follows the list past any empty paragraphs.
 */
export function withoutShapes(doc: DocumentJSON): { doc: DocumentJSON; shapes: Shape[] } {
  const held = new Set<Shape>();
  let neutral = neutralizeSpaces(doc, held);
  // End breaks and quote lines can expose another final break or quote line.
  neutral = rewriteTree(neutral, (node, quoted) => {
    const textblock = node.type === "paragraph" || node.type === "heading";
    const original = node.content ?? [];
    let content = original;
    for (;;) {
      const last = content.at(-1);
      if (textblock && last?.type === "hardbreak") {
        held.add("end-break");
        content = content.slice(0, -1);
      } else if (
        quoted &&
        textblock &&
        last?.type === "text" &&
        trailingLineFeed.test(last.text ?? "")
      ) {
        held.add("quote-line");
        const text = (last.text ?? "").replace(trailingLineFeed, "");
        content = text === "" ? content.slice(0, -1) : [...content.slice(0, -1), { ...last, text }];
      } else break;
    }
    return content === original ? node : withContent(node, content);
  });
  neutral = rewriteTree(neutral, (node) => {
    const [first, ...blocks] = node.content ?? [];
    if (
      node.type !== "list_item" ||
      first?.type !== "paragraph" ||
      first.content?.length ||
      blocks.length === 0
    )
      return node;
    held.add("empty-first-paragraph");
    const words = { ...first, content: [{ type: "text", text: "neutral" }] };
    return { ...node, content: [words, ...blocks] };
  });
  neutral = rewriteTree(neutral, (node) => {
    const blocks = node.content ?? [];
    const endsBeforeBlock = (block: DocumentJSON, index: number) =>
      index < blocks.length - 1 && endsInEmptyItem(block);
    if (node.type !== "list_item" || !blocks.some(endsBeforeBlock)) return node;
    held.add("block-after-empty-item");
    const content = blocks.map((list, index) => {
      if (!endsBeforeBlock(list, index)) return list;
      const items = list.content ?? [];
      const empty = items.slice(-1).map((item) => ({
        ...item,
        content: item.content?.map((paragraph) => ({
          ...paragraph,
          content: [{ type: "text", text: "neutral" }],
        })),
      }));
      return { ...list, content: [...items.slice(0, -1), ...empty] };
    });
    return { ...node, content };
  });
  neutral = rewriteTree(neutral, (node) => {
    const blocks = node.content ?? [];
    if (
      node.type !== "list_item" ||
      !blocks.some((_, index) => isContainerBeforeBlock(blocks, index))
    )
      return node;
    held.add("block-after-a-container");
    const content = blocks.flatMap((block, index) =>
      isContainerBeforeBlock(blocks, index) ? [block, afterContainer] : [block]
    );
    return { ...node, content };
  });
  return { doc: neutral, shapes: shapes.filter((shape) => held.has(shape)) };
}

// The editor's Enter and Tab make tight lists.
export const tight = (node: DocumentJSON): DocumentJSON => ({
  ...node,
  ...(node.attrs !== undefined && "spread" in node.attrs
    ? { attrs: { ...node.attrs, spread: false } }
    : {}),
  ...(node.content === undefined ? {} : { content: node.content.map(tight) }),
});

/** `node` with each text `X` taken out of its paragraph. */
export function emptied(node: DocumentJSON): DocumentJSON {
  if (node.content === undefined) return node;
  return withContent(node, node.content.filter((child) => child.text !== "X").map(emptied));
}
