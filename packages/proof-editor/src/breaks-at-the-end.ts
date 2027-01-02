import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";

function endOfWords(node: ProseMirrorNode): number {
  let end = node.childCount;
  while (end > 0 && node.child(end - 1).type.name === "hardbreak") end -= 1;
  return end;
}

export function holdsSeveralBreaksAlone(node: ProseMirrorNode): boolean {
  return node.childCount > 1 && endOfWords(node) === 0;
}

function withoutBreaksAtTheEnd(node: ProseMirrorNode): ProseMirrorNode {
  const end = endOfWords(node);
  return end === node.childCount
    ? node
    : node.copy(node.content.cut(0, node.content.size - (node.childCount - end)));
}

function isLoneHtml(node: ProseMirrorNode): boolean {
  return (
    node.type.name === "paragraph" && node.childCount === 1 && node.child(0).type.name === "html"
  );
}

export function breaksAtTheEndLeftOut(spec: NodeSchema): NodeSchema {
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner: (state, node) => {
        const words = withoutBreaksAtTheEnd(node);
        if (words === node || !isLoneHtml(words)) return spec.toMarkdown.runner(state, words);
        state.openNode("paragraph").next(words.content).addNode("break").closeNode();
      },
    },
  };
}
