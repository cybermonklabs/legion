import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema, SerializerState } from "@milkdown/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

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

function opensWithEmptyLine(item: ProseMirrorNode): boolean {
  return item.attrs.checked == null && opensWithEmptyParagraph(item);
}

function isEmptyTask(item: ProseMirrorNode): boolean {
  return item.attrs.checked != null && opensWithEmptyParagraph(item);
}

function writeEmptyTask(state: SerializerState, item: ProseMirrorNode): void {
  const { checked, label, listType, spread } = item.attrs;
  state.openNode("listItem", undefined, { checked, label, listType, spread });
  state.openNode("paragraph");
  state.addNode("link", [], undefined, { url: "" });
  state.closeNode();
  state.next(withoutEmptyParagraph(item).content);
  state.closeNode();
}

function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyLine(item)) return false;
  const second = item.maybeChild(1);
  if (second?.type.name === "heading") return true;
  const first =
    second?.type.name === "bullet_list" ||
    (second?.type.name === "ordered_list" && second.attrs.order === 1)
      ? second.firstChild
      : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyLine(item) && !writesSecondBlockOnMarkerLine(item);
}

function spreadAndOpensWithBlock(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.spread === true &&
    opensWithEmptyLine(item) &&
    second !== undefined &&
    second !== "paragraph" &&
    !isListType(second)
  );
}

function withSpreadSubItemsOnMarkerLine(item: ProseMirrorNode): ProseMirrorNode {
  let content = item.content;
  item.forEach((child, _offset, index) => {
    const before = index > 0 ? item.child(index - 1) : null;
    const first = child.firstChild;
    if (
      before?.type.name === "paragraph" &&
      (before.content.size > 0 || (index === 1 && isEmptyTask(item))) &&
      isListType(child.type.name) &&
      first !== null &&
      spreadAndOpensWithBlock(first)
    ) {
      const sublist = child.copy(child.content.replaceChild(0, withoutEmptyParagraph(first)));
      content = content.replaceChild(index, sublist);
    }
  });
  return content === item.content ? item : item.copy(content);
}

export function sublistOnMarkerLine(base: NodeSchema): NodeSchema {
  const spec = withBlockIdSpec(base);
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner(state, node) {
        const item = withSpreadSubItemsOnMarkerLine(
          writesSecondBlockOnMarkerLine(node) ? withoutEmptyParagraph(node) : node
        );
        if (isEmptyTask(item)) writeEmptyTask(state, item);
        else spec.toMarkdown.runner(state, item);
      },
    },
  };
}

export const nonInterruptingSublistJoin: NonNullable<RemarkStringifyOptions["join"]>[number] = (
  left,
  right,
  parent
) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  if (!left.children?.length) return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  const first = right.children.at(0);
  const opening = first?.children.at(0);
  if (opening?.type !== "paragraph" || opening.children?.length) return;
  const next = first?.children.at(1);
  if (next?.type !== "paragraph") return 1;
};
