import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { MarkdownNode, NodeSchema } from "@milkdown/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

type Join = NonNullable<RemarkStringifyOptions["join"]>[number];
type List = Extract<Parameters<Join>[1], { type: "list" }>;

function opensWithEmptyParagraph(item: ProseMirrorNode): boolean {
  const first = item.firstChild;
  return first?.type.name === "paragraph" && first.content.size === 0;
}

function isListType(name: string | undefined): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

function withoutEmptyParagraph(item: ProseMirrorNode): ProseMirrorNode {
  return item.copy(item.content.cut(item.child(0).nodeSize));
}

function isEmptiedTaskOverSublistOrHeading(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.checked != null &&
    opensWithEmptyParagraph(item) &&
    (isListType(second) || second === "heading")
  );
}

function isSpacedOverBlock(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1);
  return (
    item.attrs.spread === true &&
    item.attrs.checked == null &&
    opensWithEmptyParagraph(item) &&
    second !== null &&
    second.type.name !== "paragraph"
  );
}

function openedOnMarkerLine(item: ProseMirrorNode, markersBefore = 0): ProseMirrorNode {
  if (item.attrs.checked != null || !opensWithEmptyParagraph(item)) return item;
  if (item.childCount === 1) return markersBefore < 2 ? item : item.copy(Fragment.empty);
  const opened = withoutEmptyParagraph(item);
  const list = opened.child(0);
  if (!isListType(list.type.name)) return opened;
  const first = openedOnMarkerLine(list.child(0), markersBefore + 1);
  return opened.copy(
    opened.content.replaceChild(0, list.copy(list.content.replaceChild(0, first)))
  );
}

function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second?.type.name === "heading" || isSpacedOverBlock(item)) return true;
  const first =
    second?.type.name === "bullet_list" ||
    (second?.type.name === "ordered_list" && second.attrs.order === 1)
      ? second.firstChild
      : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  if (isSpacedOverBlock(item)) return openedLineHoldsMarkersAlone(item);
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
}

function openedLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second === null || item.attrs.checked != null) return true;
  return isListType(second.type.name) && openedLineHoldsMarkersAlone(second.child(0));
}

function holdsOnlyAnEmptyParagraph(block: MarkdownNode): boolean {
  const [only, ...rest] = block.children ?? [];
  return rest.length === 0 && only?.type === "paragraph" && !only.children?.length;
}

function closeEmptyTypedBlocksOnTheNextLine(block: MarkdownNode): void {
  for (const child of block.children ?? []) {
    if (child.type !== "containerDirective" && child.type !== "footnoteDefinition") continue;
    if (child.type === "containerDirective" && holdsOnlyAnEmptyParagraph(child)) {
      child.children = [];
    } else {
      closeEmptyTypedBlocksOnTheNextLine(child);
    }
  }
}

function keepSpacedByItsOnlyTypedBlock(item: MarkdownNode): void {
  const [only, ...rest] = item.children ?? [];
  if (only?.type !== "containerDirective" || rest.length > 0 || holdsOnlyAnEmptyParagraph(only)) {
    return;
  }
  only.children = [...(only.children ?? []), { type: "html", value: "" }];
}

export function sublistOnMarkerLine(base: NodeSchema): NodeSchema {
  const spec = withBlockIdSpec(base);
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner(state, node) {
        const item = isEmptiedTaskOverSublistOrHeading(node)
          ? node.type.create({ ...node.attrs, checked: null }, node.content, node.marks)
          : node;
        let opened = item;
        if (isSpacedOverBlock(item)) opened = openedOnMarkerLine(item);
        else if (writesSecondBlockOnMarkerLine(item)) opened = withoutEmptyParagraph(item);
        spec.toMarkdown.runner(state, opened);
        const written = state.top()?.children?.at(-1);
        if (written?.type !== "listItem") return;
        written.children ??= [];
        if (written.spread) keepSpacedByItsOnlyTypedBlock(written);
        else closeEmptyTypedBlocksOnTheNextLine(written);
      },
    },
  };
}

type Item = Extract<Parameters<Join>[2], { type: "listItem" }>;

export function opensWithSecondBlock({ checked, children }: Item): boolean {
  const [first, second] = children;
  return (
    typeof checked !== "boolean" &&
    first?.type === "paragraph" &&
    !first.children?.length &&
    second !== undefined &&
    second.type !== "paragraph"
  );
}

function cannotInterruptParagraph(list: List): boolean {
  if (list.ordered && (list.start ?? 1) !== 1) return true;
  const first = list.children.at(0);
  const opening = first?.children.at(0);
  if (first === undefined || opening === undefined) return true;
  if (opening.type === "list") return cannotInterruptParagraph(opening);
  if (opening.type !== "paragraph" || opening.children?.length) return false;
  const next = first.children.at(1);
  return next === undefined || next.type === "list" || opensWithSecondBlock(first);
}

export const nonInterruptingSublistJoin: Join = (left, right, parent) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  if (left.children?.length && cannotInterruptParagraph(right)) return 1;
};

export const blankBeforeClosingFenceJoin: Join = (_left, right, parent) =>
  (parent as MarkdownNode).type === "containerDirective" &&
  right.type === "html" &&
  right.value === ""
    ? 0
    : undefined;
