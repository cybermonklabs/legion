import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";

function withoutBreaksAtTheEnd(node: ProseMirrorNode): ProseMirrorNode {
  let end = node.childCount;
  while (end > 0 && node.child(end - 1).type.name === "hardbreak") end -= 1;
  return node.copy(node.content.cut(0, node.content.size - (node.childCount - end)));
}

export function breaksAtTheEndLeftOut(spec: NodeSchema): NodeSchema {
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner: (state, node) => spec.toMarkdown.runner(state, withoutBreaksAtTheEnd(node)),
    },
  };
}
