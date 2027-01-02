import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";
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

function isEmptiedTaskOverSublistOrHeading(item: ProseMirrorNode): boolean {
  const second = item.maybeChild(1)?.type.name;
  return (
    item.attrs.checked != null &&
    opensWithEmptyParagraph(item) &&
    (isListType(second) || second === "heading")
  );
}

function spacedBeforeBlock(item: ProseMirrorNode, second: ProseMirrorNode | null): boolean {
  return (
    item.attrs.spread === true &&
    item.attrs.checked == null &&
    second !== null &&
    second.type.name !== "paragraph" &&
    !isListType(second.type.name)
  );
}

function writesSecondBlockOnMarkerLine(item: ProseMirrorNode): boolean {
  if (!opensWithEmptyParagraph(item)) return false;
  const second = item.maybeChild(1);
  if (second?.type.name === "heading" || spacedBeforeBlock(item, second)) return true;
  const first =
    second?.type.name === "bullet_list" ||
    (second?.type.name === "ordered_list" && second.attrs.order === 1)
      ? second.firstChild
      : null;
  return first !== null && !firstLineHoldsMarkersAlone(first);
}

function firstLineHoldsMarkersAlone(item: ProseMirrorNode): boolean {
  return opensWithEmptyParagraph(item) && !writesSecondBlockOnMarkerLine(item);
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
        spec.toMarkdown.runner(
          state,
          writesSecondBlockOnMarkerLine(item) ? withoutEmptyParagraph(item) : item
        );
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
  if (next === undefined || next.type === "list") return 1;
  if (next.type !== "paragraph" && typeof first?.checked !== "boolean") return 1;
};
