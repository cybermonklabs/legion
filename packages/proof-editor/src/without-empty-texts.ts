/**
 * Writes the Markdown writers' trees without their empty text nodes, and without the strong,
 * emphasis and strikethrough marks over no words, of the tree Milkdown's serializer builds, so a
 * link that opens a marked run is written back as the same words, and a mark over nothing is
 * written as nothing. It also writes a mark whose delimiter run cannot open or close beside U+000B
 * or U+0085 as no mark, and the other marks of such a paragraph so that none of their runs stands
 * where a reader cannot open or close it beside either character (./undelimitable-marks.ts).
 *
 * With `link` first among the schema's marks, a link that opens a run under emphasis and strong
 * takes both inside it, and the run goes on after it on its own. An empty text just before that
 * rest of the run would make remark-stringify open it with a character reference of no character
 * (`remarkWithoutEmptyTexts`). An empty text writes nothing, so the words written are the same
 * without it.
 *
 * A mark over no words would be written as its runs alone, with nothing between them, which read
 * as literal delimiters, so the mark goes with its empty texts and is written as nothing. Where it
 * opened a line, the text after it then opens the line, so mdast-util-to-markdown's own rule
 * writes a space or a tab that starts it as a reference, which a reader would otherwise trim.
 * Milkdown's serializer left both behind where it moved the spaces at a mark's edges out of it;
 * the patched serializer keeps them inside the mark (docs/upstream.md, `@milkdown/transformer`).
 *
 * It judges each paragraph, heading and table cell for that once its empty texts and its marks over
 * no words are gone (`withoutUndelimitableMarks`): neither holds a character a run stands beside.
 *
 * In each container, the empty paragraphs that alone stand between two lists of one kind go too
 * (`withoutEmptyParagraphsBetweenLists`). Markdown has no form for an empty paragraph, and the
 * blank lines it would write leave the two lists one list; without them the second list takes its
 * kind's other marker (`*` and `-`, `.` and `)`), as a list right after a list of its kind does, so
 * the two read back as two lists, and writing that reading again gives the same bytes.
 *
 * Writer only: it wraps the compiler remark-stringify sets, which a parse never runs, so it cannot
 * change what a document reads as. `serializeProcessor` in `./lib-headless`, the one writer, which
 * the live editor writes through too (`./lib`), installs it right after remark-stringify.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Processor } from "unified";
import { mergeWordMarks } from "./inline-attention.js";
import { DELIMITER_MARKS, withoutUndelimitableMarks } from "./undelimitable-marks.js";
import { fitsTheCap, PastTheCeiling, standaloneTrial } from "./writing-ceiling.js";

/** Whether `node` is a paragraph that holds nothing. */
function isEmptyParagraph(node: MarkdownNode): boolean {
  return node.type === "paragraph" && (node.children?.length ?? 0) === 0;
}

/** `children` without each run of empty paragraphs that stands between two lists of one kind,
 *  both bullet or both ordered. */
function withoutEmptyParagraphsBetweenLists(children: MarkdownNode[]): MarkdownNode[] {
  const kept: MarkdownNode[] = [];
  for (let index = 0; index < children.length; index += 1) {
    const child = children[index] as MarkdownNode;
    if (!isEmptyParagraph(child)) {
      kept.push(child);
      continue;
    }
    let next = index + 1;
    while (next < children.length && isEmptyParagraph(children[next] as MarkdownNode)) next += 1;
    const before = kept.at(-1);
    const after = children[next];
    if (
      before?.type !== "list" ||
      after?.type !== "list" ||
      Boolean(before.ordered) !== Boolean(after.ordered)
    ) {
      for (let at = index; at < next; at += 1) kept.push(children[at] as MarkdownNode);
    }
    index = next - 1;
  }
  return kept;
}

/** `node` without its empty texts, and without the strong, emphasis and strikethrough marks that
 *  hold no node once theirs are gone, nor the empty paragraphs between two lists of one kind
 *  (`withoutEmptyParagraphsBetweenLists`); with `undelimitable`, a paragraph, heading or table
 *  cell then with its marks written so that no run stands where a reader cannot open or close it
 *  beside U+000B or U+0085 (`withoutUndelimitableMarks`). */
function withoutEmptyTexts(node: MarkdownNode, undelimitable: boolean): MarkdownNode {
  if (node.children === undefined) return node;
  const kept = {
    ...node,
    children: mergeWordMarks(
      withoutEmptyParagraphsBetweenLists(
        node.children
          .filter((child) => child.type !== "text" || child.value !== "")
          .map((child) => withoutEmptyTexts(child, undelimitable))
          .filter((child) => !DELIMITER_MARKS.includes(child.type) || child.children?.length !== 0)
      ) as never
    ) as MarkdownNode[],
  };
  return undelimitable ? withoutUndelimitableMarks(kept) : kept;
}

/** The mdast nodes whose children are one run of phrasing. */
const TEXTBLOCKS: readonly string[] = ["paragraph", "heading", "tableCell"];

/** A `~` or `_` written as it is: the first character of a strong's or emphasis's words where
 *  U+0085 stands right before its opening run (`withMarkersAfterNextLine`). */
const ATTENTION_MARKER = "attentionMarker";

/** A textblock as a reader holds it: its text, and each mark's type over each range it covers,
 *  touching ranges of one mark joined, whatever nodes hold them. An empty one is undefined. */
function readingOf(block: MarkdownNode): string | undefined {
  let text = "";
  const ranges = new Map<string, [number, number][]>();
  const cover = (mark: string, from: number, to: number): void => {
    if (from === to) return;
    const held = ranges.get(mark) ?? [];
    const last = held.at(-1);
    if (last !== undefined && last[1] >= from) last[1] = Math.max(last[1], to);
    else held.push([from, to]);
    ranges.set(mark, held);
  };
  const visit = (node: MarkdownNode): void => {
    const from = text.length;
    if (node.children !== undefined) {
      for (const child of node.children) visit(child);
      if (DELIMITER_MARKS.includes(node.type)) cover(node.type, from, text.length);
      else if (node.type === "link") cover(`link ${String(node.url)}`, from, text.length);
      return;
    }
    if (node.type === "text" || node.type === "inlineCode" || node.type === ATTENTION_MARKER) {
      text += String(node.value ?? "");
      if (node.type === "inlineCode") cover("code", from, text.length);
    } else {
      text += node.type === "break" ? "\n" : "\uFFFC";
    }
  };
  for (const child of block.children ?? []) visit(child);
  if (text === "") return undefined;
  return JSON.stringify([text, [...ranges].sort(([one], [other]) => (one < other ? -1 : 1))]);
}

/** The textblocks of `node` that hold something, in document order. */
export function textblocksOf(node: MarkdownNode, found: MarkdownNode[] = []): MarkdownNode[] {
  if (TEXTBLOCKS.includes(node.type)) {
    if (readingOf(node) !== undefined) found.push(node);
  } else {
    for (const child of node.children ?? []) textblocksOf(child, found);
  }
  return found;
}

/** Whether `node` is a strong or an emphasis, whose runs of `*` join a neighbour's. */
function isStrongOrEmphasis(node: MarkdownNode): boolean {
  return node.type === "strong" || node.type === "emphasis";
}

/**
 * `block` with the first character of a strong's or emphasis's words, where it is `~` or `_` and
 * U+0085 is the character right before the mark's opening run, a node of its own that is written
 * as it is (`ATTENTION_MARKER`). U+0085 is neither whitespace nor punctuation to the reader, so a
 * run right after it opens only before a letter or before `*`, `_` or `~` (micromark's attention
 * markers); the writer's escape of such a character puts a backslash there, before which the run
 * does not open. The runs of strong and emphasis marks that touch are one run, so the character
 * before it is the last one written before the first of them. `block` itself where it holds none.
 */
function withMarkersAfterNextLine(block: MarkdownNode): MarkdownNode {
  let before = "";
  let changed = false;
  const visit = (nodes: readonly MarkdownNode[], afterRun: boolean): MarkdownNode[] =>
    nodes.flatMap((node, index): MarkdownNode[] => {
      const opens = afterRun && index === 0;
      if (node.children !== undefined) {
        const joins = isStrongOrEmphasis(node);
        if (!joins) before = "";
        const children = visit(node.children, joins);
        if (!joins) before = "";
        return [{ ...node, children }];
      }
      if (node.type !== "text" || typeof node.value !== "string") {
        before = "";
        return [node];
      }
      const { value } = node;
      const first = value.charAt(0);
      const split = opens && before === "\u0085" && (first === "~" || first === "_");
      before = value.slice(-1);
      if (!split) return [node];
      changed = true;
      const marker: MarkdownNode = { type: ATTENTION_MARKER, value: first };
      return value.length === 1 ? [marker] : [marker, { ...node, value: value.slice(1) }];
    });
  const children = visit(block.children ?? [], false);
  return changed ? { ...block, children } : block;
}

/** `node` with each of its nodes that is a key of `replaced` replaced by that key's value. */
export function withReplaced(
  node: MarkdownNode,
  replaced: ReadonlyMap<MarkdownNode, MarkdownNode>
): MarkdownNode {
  const other = replaced.get(node);
  if (other !== undefined) return other;
  if (node.children === undefined || TEXTBLOCKS.includes(node.type)) return node;
  return { ...node, children: node.children.map((child) => withReplaced(child, replaced)) };
}

/**
 * unified plugin, used after remark-stringify: the writer it set writes the tree without its empty
 * text nodes, without the marks over no words, and without the marks whose run cannot open or
 * close beside U+000B or U+0085. An empty text inside a mark, as in `***[a](u) [b](v)***` read as
 * an emphasis that holds an empty text and a strong, which holds an empty text and the link `b`,
 * would break the reference a run asks for: when a strong or emphasis run asks for the character
 * before it to be written as a character
 * reference, remark-stringify (`containerPhrasing` in mdast-util-to-markdown) takes the last
 * character the node before it wrote. An empty text writes none, so the reference would be that of
 * no character, `&#xNAN;`, which reads back as those seven characters.
 *
 * A textblock that holds U+0085 is then read back by `readSyntax`, the engine's own reader with
 * its transforms, and where it does not read as the textblock the editor holds, with every mark,
 * the writer tries it written with its marks as they are held, and with a `~` or `_` right after a
 * run that opens after U+0085 written as it is (`withMarkersAfterNextLine`), each alone and then
 * in the document. The first that reads back as the textblock is written; where none does, the
 * textblock is written as before. A document without U+0085 is written once and read never.
 *
 * A write held to a ceiling (`PastTheCeiling`, ./writing-ceiling.ts) stops each whole writing that
 * passes it. A separate byte cap excludes an oversized second writing before its read-back:
 * choosing it would refuse a document whose first writing fits. Neither bound is relative to the
 * first writing's length. A textblock written alone to read a spelling is held to a bound of its
 * own, derived from the document (`writingCeiling`), so no spelling stops for the document's
 * ceiling and lets a later one in; one past that bound refuses the write. Where the first writing
 * did not fit, no read of it says which textblocks it wrote as they are held, so each textblock
 * holding U+0085 is read from its writing alone, as each spelling tried is.
 */
export function remarkWithoutEmptyTexts(
  this: Processor,
  readSyntax: (markdown: string) => unknown
): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkWithoutEmptyTexts wraps the compiler remark-stringify sets");
  }
  const data = this.data();
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  const marker = (node: { value?: unknown }): string => String(node.value ?? "");
  marker.peek = marker;
  data.toMarkdownExtensions.push({ handlers: { [ATTENTION_MARKER]: marker } } as never);
  const read = (markdown: string): MarkdownNode => readSyntax(markdown) as MarkdownNode;
  // unified types the tree as a node of any kind; it is the one Milkdown's serializer built.
  this.compiler = (tree, file) => {
    let past: PastTheCeiling | undefined;
    /** `node`, a whole writing, written, or undefined where it passed the write's ceiling. */
    const fitting = (node: unknown) => {
      try {
        return compile(node as never, file);
      } catch (error) {
        if (!(error instanceof PastTheCeiling)) throw error;
        past = error;
        return undefined;
      }
    };
    /** How `block` reads written alone as a paragraph, where it writes one textblock. */
    const aloneReading = (block: MarkdownNode): string | undefined => {
      const alone = standaloneTrial(() =>
        compile({ type: "root", children: [{ ...block, type: "paragraph" }] } as never, file)
      );
      const [reading, ...rest] =
        typeof alone === "string" ? textblocksOf(read(alone)).map(readingOf) : [];
      return rest.length === 0 ? reading : undefined;
    };
    const written = withoutEmptyTexts(tree as MarkdownNode, true);
    const markdown = fitting(written);
    if (markdown !== undefined && (typeof markdown !== "string" || !markdown.includes("\u0085"))) {
      return markdown;
    }
    const held = textblocksOf(withoutEmptyTexts(tree as MarkdownNode, false));
    const blocks = textblocksOf(written);
    const wants = held.map(readingOf);
    // The first writing did not fit: where no other may be kept, none fits.
    if (
      markdown === undefined &&
      (blocks.length !== held.length || !wants.some((want) => want?.includes("\u0085")))
    ) {
      throw past;
    }
    const readsAs = (candidate: string): (string | undefined)[] | undefined => {
      const have = textblocksOf(read(candidate)).map(readingOf);
      return have.length === wants.length ? have : undefined;
    };
    const before =
      markdown === undefined
        ? blocks.map((block, index) =>
            wants[index]?.includes("\u0085") ? aloneReading(block) : undefined
          )
        : blocks.length === held.length
          ? readsAs(markdown as string)
          : undefined;
    if (before === undefined) {
      if (markdown === undefined) throw past;
      return markdown;
    }
    const replaced = new Map<MarkdownNode, MarkdownNode>();
    const tried: number[] = [];
    held.forEach((block, index) => {
      const want = wants[index];
      if (before[index] === want || !want?.includes("\u0085")) return;
      const candidates = [
        block,
        withMarkersAfterNextLine(block),
        withMarkersAfterNextLine(blocks[index] as MarkdownNode),
      ];
      const exact = candidates.find(
        (candidate, at) => candidates.indexOf(candidate) === at && aloneReading(candidate) === want
      );
      if (exact === undefined) return;
      replaced.set(blocks[index] as MarkdownNode, exact);
      tried.push(index);
    });
    // The last writing is the one answered, so what a writing records is that writing's.
    if (replaced.size > 0) {
      const again = fitting(withReplaced(written, replaced));
      const after = typeof again === "string" && fitsTheCap(again) ? readsAs(again) : undefined;
      if (
        typeof again === "string" &&
        after !== undefined &&
        tried.every((index) => after[index] === wants[index]) &&
        before.every((reading, index) => reading !== wants[index] || after[index] === wants[index])
      ) {
        return again;
      }
    }
    if (markdown === undefined) throw past;
    return held.some(
      (_, index) => before[index] !== wants[index] && wants[index]?.includes("\u0085")
    )
      ? compile(written, file)
      : markdown;
  };
}
