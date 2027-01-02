import type { MarkdownNode, NodeSchema } from "@milkdown/transformer";
import { fromMarkdown } from "mdast-util-from-markdown";
import type { defaultHandlers } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";
import { strictHtmlFlowSyntax } from "./html-blocks.js";

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];
type ListHandler = typeof defaultHandlers.list;

function isEmptyParagraph(block: MarkdownNode | undefined): boolean {
  return block?.type === "paragraph" && !block.children?.length;
}

function isTask(item: MarkdownNode | undefined): boolean {
  return typeof item?.checked === "boolean";
}

function hidesBlockBelowMarker(item: MarkdownNode | undefined): item is MarkdownNode {
  return !isTask(item) && isEmptyParagraph(item?.children?.at(0)) && item?.children?.at(1) != null;
}

function openOnMarkerLine(item: MarkdownNode | undefined): void {
  if (!hidesBlockBelowMarker(item)) return;
  item.children?.shift();
  const opening = item.children?.at(0);
  if (opening?.type === "list") openOnMarkerLine(opening.children?.at(0));
}

function interruptsParagraph(block: MarkdownNode | undefined): boolean {
  const first = block?.children?.at(0);
  if (block?.type === "blockquote" || block?.type === "footnoteDefinition") {
    return interruptsParagraph(first);
  }
  if (block?.type !== "list") return true;
  if (block.ordered && (block.start ?? 1) !== 1) return false;
  const [opening, next] = first?.children ?? [];
  if (opening === undefined) return false;
  if (!isEmptyParagraph(opening)) return interruptsParagraph(opening);
  return next !== undefined && (isTask(first) || next.type === "paragraph");
}

function withFirstLineOpened(block: MarkdownNode): MarkdownNode {
  if (!["blockquote", "footnoteDefinition", "list", "listItem"].includes(block.type)) return block;
  const hides = block.type === "listItem" && hidesBlockBelowMarker(block);
  const [first, ...rest] = block.children?.slice(hides ? 1 : 0) ?? [];
  if (first === undefined) return block;
  return { ...block, children: [withFirstLineOpened(first), ...rest] };
}

function isTypedBlockOrFootnote(block: MarkdownNode | undefined): block is MarkdownNode {
  return block?.type === "containerDirective" || block?.type === "footnoteDefinition";
}

function htmlIn(block: MarkdownNode): string | undefined {
  const inlines = block.type === "paragraph" ? (block.children ?? []) : [];
  if (inlines.at(0)?.type !== "html") return undefined;
  return inlines
    .map(({ type, value }) => (type === "break" ? "\\\n" : String(value ?? "w")))
    .join("");
}

function kindsRead(markdown: string): string[] {
  const { children } = fromMarkdown(markdown, { extensions: [strictHtmlFlowSyntax] });
  return children.map(({ type }) => type);
}

function leftOpen(
  block: MarkdownNode | undefined,
  container: MarkdownNode | undefined
): "words" | "table" | "html" | "nothing" {
  if (block?.type === "table") return "table";
  if (block?.type !== "paragraph" || isEmptyParagraph(block)) return "nothing";
  const html = htmlIn(block);
  const opensTask = isTask(container) && container?.children?.at(0) === block;
  if (html === undefined || opensTask) return "words";
  const read = kindsRead(`${html}\n***`);
  if (read.at(-1) === "html") return "html";
  return read.at(-2) === "html" ? "nothing" : "words";
}

function holdsLineBreak({ type, value, children }: MarkdownNode): boolean {
  if (type === "break" || String(value ?? "").includes("\n")) return true;
  return children?.some(holdsLineBreak) === true;
}

function opensWithWords(block: MarkdownNode, above: "words" | "table"): boolean {
  if (block.type === "table") return true;
  if (block.type === "heading") return Number(block.depth) < 3 && holdsLineBreak(block);
  const html = htmlIn(block);
  if (html === undefined) return block.type === "paragraph";
  return !kindsRead(above === "table" ? html : `w\n${html}`).includes("html");
}

function writeWithoutBlankLines(container: MarkdownNode): void {
  const blocks = container.children ?? [];
  for (const [index, block] of blocks.entries()) {
    if (block.type === "containerDirective" && isEmptyParagraph(block.children?.at(0))) {
      block.children?.shift();
    }
    if (isTypedBlockOrFootnote(block)) {
      block.spread = false;
      writeWithoutBlankLines(block);
    }
    const opened = withFirstLineOpened(block);
    const above = index > 0 ? blocks[index - 1] : undefined;
    if (leftOpen(above, container) === "words" && interruptsParagraph(opened)) {
      blocks[index] = opened;
    }
  }
}

function writesBlankLine(container: MarkdownNode): boolean {
  const [only, ...rest] = container.children ?? [];
  if (rest.length > 0) return true;
  if (isEmptyParagraph(only)) return container.type === "containerDirective";
  return isTypedBlockOrFootnote(only) && writesBlankLine(only);
}

function openingTypedBlock(item: MarkdownNode | undefined): MarkdownNode | undefined {
  let block = item?.children?.at(0);
  while (block?.type === "footnoteDefinition") block = block.children?.at(0);
  return block?.type === "containerDirective" ? block : undefined;
}

const blankLine: MarkdownNode = { type: "html", value: "" };

function isBlankLine(block: MarkdownNode | undefined): boolean {
  return block?.type === blankLine.type && block.value === blankLine.value;
}

function writeItem(item: MarkdownNode): void {
  item.children ??= [];
  const [opening, second] = item.children;
  const opensSublist = second?.type === "list";
  const opensHeading = second?.type === "heading";
  if (isEmptyParagraph(opening) && (opensSublist || opensHeading)) item.checked = null;
  if (item.spread) {
    if (second?.type !== "paragraph") openOnMarkerLine(item);
    if (!writesBlankLine(item)) openingTypedBlock(item)?.children?.push({ ...blankLine });
    return;
  }
  if (
    hidesBlockBelowMarker(item) &&
    (opensHeading || (opensSublist && interruptsParagraph(second)))
  ) {
    item.children.shift();
  }
  writeWithoutBlankLines(item);
}

export function writtenListItem(base: NodeSchema): NodeSchema {
  const spec = withBlockIdSpec(base);
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner(state, node) {
        spec.toMarkdown.runner(state, node);
        const item = state.top()?.children?.at(-1);
        if (item?.type === "listItem") writeItem(item);
      },
    },
  };
}

function lastInnermostList(list: MarkdownNode): MarkdownNode {
  const last = list.children?.at(-1)?.children?.at(-1);
  return last?.type === "list" ? lastInnermostList(last) : list;
}

function blankLineBelowSpacesItem(
  container: MarkdownNode,
  below: MarkdownNode,
  written: readonly string[]
): boolean {
  if (container.type === "footnoteDefinition") {
    return ["blockquote", "footnoteDefinition", "list"].includes(below.type);
  }
  return container.type === "containerDirective" && written.includes("footnoteDefinition");
}

const markersUpTo = new WeakMap<object, string>();

const writeList: ListHandler = (list, parent, state, info) => {
  const index = state.indexStack.at(-1) ?? 0;
  const markers = index === 0 && parent ? (markersUpTo.get(parent) ?? "") : "";
  const exit = state.enter("list");
  const outerBullet = state.bulletCurrent;
  let bullet = state.bulletLastUsed === "." ? ")" : ".";
  if (!list.ordered) {
    const above = index > 0 ? parent?.children.at(index - 1) : undefined;
    const taken = above?.type === "list" ? state.bulletLastUsed : undefined;
    const holdsRule = list.children.some((item) => item.children.at(0)?.type === "thematicBreak");
    const opening = list.children.at(0)?.children.at(0) as MarkdownNode | undefined;
    const readsAsRule = (sign: string) =>
      (holdsRule && sign === "*") || (isEmptyParagraph(opening) && markers.endsWith(sign + sign));
    const usual = holdsRule || state.bulletLastUsed === "*" ? "-" : "*";
    bullet = [usual, "*", "-", "+"].find((sign) => sign !== taken && !readsAsRule(sign)) ?? usual;
  }
  const below = parent?.children.at(index + 1) as MarkdownNode | undefined;
  if (below && blankLineBelowSpacesItem(parent as MarkdownNode, below, state.stack)) {
    const block = openingTypedBlock(lastInnermostList(list as MarkdownNode).children?.at(-1));
    if (isBlankLine(block?.children?.at(-1))) block?.children?.pop();
  }
  for (const [at, item] of list.children.entries()) {
    markersUpTo.set(item, (at === 0 ? markers : "") + bullet);
  }
  state.bulletCurrent = bullet;
  const written = state.containerFlow(list, info);
  state.bulletLastUsed = bullet;
  state.bulletCurrent = outerBullet;
  exit();
  return written;
};

export const listHandlers = { list: writeList };

const nonInterruptingBlockJoin: Join = (left, right, parent) => {
  if (!("spread" in parent) || parent.spread) return;
  if (leftOpen(left as MarkdownNode, parent as MarkdownNode) !== "words") return;
  if (!interruptsParagraph(right as MarkdownNode)) return 1;
};

function runsOnFrom(above: MarkdownNode, below: MarkdownNode, container: MarkdownNode): boolean {
  if (above.type === "blockquote" && below.type === "blockquote") return true;
  const open = leftOpen(above, container);
  if (open === "html") return true;
  if (open === "table") return opensWithWords(below, open);
  if (open === "words") return false;
  let last: MarkdownNode | undefined = above;
  let around = container;
  while (last && ["blockquote", "list", "listItem", "footnoteDefinition"].includes(last.type)) {
    around = last;
    last = last.children?.at(-1);
  }
  const inside = leftOpen(last, around);
  if (inside === "table") return below.type === "table";
  return inside === "words" && opensWithWords(below, inside);
}

function keepsBlankLineBelow(
  list: MarkdownNode,
  below: MarkdownNode,
  container: MarkdownNode,
  written: readonly string[]
): boolean {
  const innermost = lastInnermostList(list);
  const item = innermost.children?.at(-1);
  if (blankLineBelowSpacesItem(container, below, written)) return item?.spread === true;
  if (!written.includes("blockquote")) return false;
  const inFootnote = container.type === "footnoteDefinition";
  const endsInQuote = item?.children?.at(-1)?.type === "blockquote";
  return inFootnote || innermost.spread === true || endsInQuote;
}

const tightBlocksJoin: Join = (left, right, parent, state) => {
  if (!("spread" in parent) || parent.spread) return;
  const above = left as MarkdownNode;
  const below = right as MarkdownNode;
  const container = parent as MarkdownNode;
  if (isTypedBlockOrFootnote(container) && above.type === "list") {
    if (keepsBlankLineBelow(above, below, container, state.stack)) return 1;
  }
  if (runsOnFrom(above, below, container)) return 1;
  const ended = above.type === "paragraph" && leftOpen(above, container) === "nothing";
  if (ended && !isEmptyParagraph(above)) return 0;
  if (below.type === "paragraph" && !opensWithWords(below, "words")) return 0;
};

const blankBeforeClosingFenceJoin: Join = (_left, right, parent) =>
  (parent as MarkdownNode).type === "containerDirective" && isBlankLine(right as MarkdownNode)
    ? 0
    : undefined;

export const listSpacingJoins: Join[] = [
  nonInterruptingBlockJoin,
  tightBlocksJoin,
  blankBeforeClosingFenceJoin,
];
