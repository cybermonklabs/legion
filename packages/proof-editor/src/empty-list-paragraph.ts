import type { MarkdownNode } from "@milkdown/transformer";
import { gfmTaskListItemToMarkdown } from "mdast-util-gfm-task-list-item";
import type { defaultHandlers } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import { hardBreakHandlers } from "./hard-break-before-html.js";

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];
type ListHandler = typeof defaultHandlers.list;
type ListItemHandler = typeof defaultHandlers.listItem;

const LARGEST_LIST_NUMBER = 999_999_999;

function isEmptyParagraph(block: MarkdownNode | undefined): boolean {
  return block?.type === "paragraph" && !block.children?.length;
}

function isTask(item: MarkdownNode | undefined): boolean {
  return typeof item?.checked === "boolean";
}

function hidesBlockBelowMarker(item: MarkdownNode | undefined): item is MarkdownNode {
  return isEmptyParagraph(item?.children?.at(0)) && item?.children?.at(1) != null;
}

function openOnMarkerLine(item: MarkdownNode | undefined): void {
  if (!hidesBlockBelowMarker(item)) return;
  item.children?.shift();
  const opening = item.children?.at(0);
  if (opening?.type === "list") openOnMarkerLine(opening.children?.at(0));
}

function interruptsParagraph(block: MarkdownNode | undefined, onceOpened = false): boolean {
  const first = block?.children?.at(0);
  if (block?.type === "blockquote" || block?.type === "footnoteDefinition") {
    return interruptsParagraph(first, onceOpened);
  }
  if (block?.type !== "list") return true;
  if (block.ordered && (block.start ?? 1) !== 1) return false;
  const opens = onceOpened && hidesBlockBelowMarker(first);
  const opening = first?.children?.at(opens ? 1 : 0);
  return (
    opening !== undefined && !isEmptyParagraph(opening) && interruptsParagraph(opening, onceOpened)
  );
}

function openBelowWords(block: MarkdownNode | undefined): void {
  const first = block?.children?.at(0);
  if (block?.type === "blockquote" || block?.type === "footnoteDefinition") openBelowWords(first);
  if (block?.type !== "list") return;
  if (hidesBlockBelowMarker(first)) first.children?.shift();
  openBelowWords(first?.children?.at(0));
}

function blankLine(): MarkdownNode {
  return { type: "html", value: "" };
}

function isBlankLine(block: unknown): boolean {
  const { type, value } = block as MarkdownNode;
  return type === "html" && value === "";
}

function quotesList(block: MarkdownNode): boolean {
  const first = block.type === "blockquote" ? block.children?.at(0) : undefined;
  return first !== undefined && (first.type === "list" || quotesList(first));
}

function isComment(block: MarkdownNode, container: MarkdownNode | undefined): boolean {
  if (isTask(container) && container?.children?.at(0) === block) return false;
  const [only, ...rest] = block.type === "paragraph" ? (block.children ?? []) : [];
  if (only?.type !== "html" || rest.length > 0) return false;
  return /^<!--.*-->[^\n]*$/s.test(String(only.value));
}

function isWords(block: MarkdownNode | undefined, container: MarkdownNode | undefined): boolean {
  return block?.type === "paragraph" && !isEmptyParagraph(block) && !isComment(block, container);
}

function writeWithoutBlankLines(container: MarkdownNode): void {
  let above: MarkdownNode | undefined;
  for (const block of container.children ?? []) {
    if (block.type === "containerDirective" && isEmptyParagraph(block.children?.at(0))) {
      block.children?.shift();
    }
    if (block.type === "containerDirective" || block.type === "footnoteDefinition") {
      block.spread = false;
      writeWithoutBlankLines(block);
    }
    if (isWords(above, container)) {
      if (interruptsParagraph(block, true)) openBelowWords(block);
      else if (quotesList(block)) block.children?.unshift(blankLine());
    }
    above = block;
  }
}

function writesBlankLine(container: MarkdownNode): boolean {
  const [only, ...rest] = container.children ?? [];
  if (rest.length > 0) return true;
  if (isEmptyParagraph(only)) return container.type === "containerDirective";
  return (
    (only?.type === "containerDirective" || only?.type === "footnoteDefinition") &&
    writesBlankLine(only)
  );
}

function writeBlankLineInTypedBlock(item: MarkdownNode): void {
  let block = item.children?.at(0);
  while (block?.type === "footnoteDefinition") block = block.children?.at(0);
  if (block?.type === "containerDirective") block.children?.push(blankLine());
}

function writeItem(item: MarkdownNode): void {
  const [opening, second] = item.children ?? [];
  if (opening !== undefined && isTask(item) && isEmptyParagraph(opening)) {
    opening.children = [{ type: "link", url: "", children: [] }];
  }
  if (item.spread) {
    openOnMarkerLine(item);
    if (!writesBlankLine(item)) writeBlankLineInTypedBlock(item);
    return;
  }
  const opensOnMarkerLine =
    second?.type === "heading" || (second?.type === "list" && interruptsParagraph(second));
  if (hidesBlockBelowMarker(item) && opensOnMarkerLine) item.children?.shift();
  writeWithoutBlankLines(item);
}

interface Surroundings {
  readonly quote: boolean;
  readonly footnote: boolean;
}

function readsBlankLineAtItsEnd(list: MarkdownNode | undefined, around: Surroundings): boolean {
  if (list?.type !== "list" || !around.quote) return false;
  const item = list.children?.at(-1);
  const last = item?.children?.at(-1);
  if (last?.type === "list") return readsBlankLineAtItsEnd(last, around);
  return Boolean(around.footnote ? item?.spread && item.children?.length === 1 : list.spread);
}

function writtenBlocks(container: MarkdownNode, around: Surroundings): MarkdownNode[] {
  const blocks = container.children ?? [];
  const written = blocks.filter((block) => !isEmptyParagraph(block));
  const [next] = written;
  const keepsOpening =
    next === undefined ||
    (container.type === "listItem" && (isTask(container) || next.type !== "paragraph"));
  const [opening, closing] = [blocks.at(0), blocks.at(-1)];
  if (closing && isEmptyParagraph(closing) && readsBlankLineAtItsEnd(written.at(-1), around)) {
    written.push(closing);
  }
  if (keepsOpening && opening && isEmptyParagraph(opening)) written.unshift(opening);
  return written;
}

function settleBlocks(container: MarkdownNode, outside: Surroundings): void {
  if (container.children === undefined) return;
  const around = {
    quote: outside.quote || container.type === "blockquote",
    footnote: outside.footnote || container.type === "footnoteDefinition",
  };
  for (const block of container.children) settleBlocks(block, around);
  container.children = writtenBlocks(container, around);
  if (container.type === "listItem") writeItem(container);
}

const writeRoot: typeof hardBreakHandlers.root = (root, parent, state, info) => {
  settleBlocks(root as MarkdownNode, { quote: false, footnote: false });
  return hardBreakHandlers.root(root, parent, state, info);
};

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

const writeMarkedItem = gfmTaskListItemToMarkdown().handlers?.listItem as ListItemHandler;

const writeListItem: ListItemHandler = (item, list, state, info) => {
  if (list?.type !== "list") return writeMarkedItem(item, list, state, info);
  const index = list.children.indexOf(item);
  const start = Math.min((list.start ?? 1) + index, LARGEST_LIST_NUMBER) - index;
  return writeMarkedItem(item, { ...list, start }, state, info);
};

export const listHandlers = { root: writeRoot, list: writeList, listItem: writeListItem };

const nonInterruptingBlockJoin: Join = (left, right, parent) => {
  if (!("spread" in parent) || !isWords(left as MarkdownNode, parent as MarkdownNode)) return;
  if (!interruptsParagraph(right as MarkdownNode)) return 1;
};

function endsInWords(block: MarkdownNode | undefined, container?: MarkdownNode): boolean {
  const holds = ["blockquote", "list", "listItem", "footnoteDefinition"];
  if (!holds.includes(block?.type ?? "")) return isWords(block, container);
  return endsInWords(block?.children?.at(-1), block);
}

function runsOnFrom(left: MarkdownNode, right: MarkdownNode): boolean {
  if (left.type === "blockquote" && right.type === "blockquote") return true;
  if (right.type === "paragraph") return left.type === "table" || endsInWords(left);
  if (right.type !== "table" || left.type === "paragraph") return false;
  return left.type === "table" || endsInWords(left);
}

function keepsBlankLineBelow(
  list: MarkdownNode,
  below: MarkdownNode,
  container: MarkdownNode,
  written: readonly string[]
): boolean {
  const item = list.children?.at(-1);
  const last = item?.children?.at(-1);
  if (last?.type === "list") return keepsBlankLineBelow(last, below, container, written);
  const quoted = written.includes("blockquote");
  if (container.type === "footnoteDefinition") {
    const opensContainer = ["blockquote", "footnoteDefinition", "list"].includes(below.type);
    return opensContainer ? item?.spread === true : quoted;
  }
  if (written.includes("footnoteDefinition")) return item?.spread === true;
  return quoted && (list.spread === true || last?.type === "blockquote");
}

const tightBlocksJoin: Join = (left, right, parent, state) => {
  if (!("spread" in parent) || parent.spread) return;
  const above = left as MarkdownNode;
  const below = right as MarkdownNode;
  const container = parent as MarkdownNode;
  const inItem = container.type === "listItem" || container.type === "list";
  if (!inItem && above.type === "list") {
    if (keepsBlankLineBelow(above, below, container, state.stack)) return 1;
  }
  if (isComment(above, container) || isComment(below, container)) return 0;
  if (!inItem && runsOnFrom(above, below)) return 1;
};

const blankLineJoin: Join = (left, right) =>
  isBlankLine(left) || isBlankLine(right) ? 0 : undefined;

export const listSpacingJoins: Join[] = [nonInterruptingBlockJoin, tightBlocksJoin, blankLineJoin];
