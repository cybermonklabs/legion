import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

const follower = { "data-prose-follower": "" };
const spacingEnds: ReadonlySet<string> = new Set(["h2", "h3", "h4"]);

function endsSpacing(node: ProseMirrorNode): boolean {
  if (node.type.name === "hr") return true;
  const level: unknown = node.attrs.level;
  return node.type.name === "heading" && spacingEnds.has(`h${String(level)}`);
}

function followers(doc: ProseMirrorNode): DecorationSet {
  const marks: Decoration[] = [];
  let previous: ProseMirrorNode | undefined;
  doc.forEach((node, offset) => {
    if (previous !== undefined && endsSpacing(previous)) {
      marks.push(Decoration.node(offset, offset + node.nodeSize, follower));
    }
    previous = node;
  });
  return DecorationSet.create(doc, marks);
}

export const proseFollowersPlugin = $prose(() => {
  const drawn = new WeakMap<ProseMirrorNode, DecorationSet>();
  return new Plugin({
    key: new PluginKey("prose-followers"),
    props: {
      attributes: { "data-prose-marks-followers": "" },
      decorations: ({ doc }) => {
        const known = drawn.get(doc);
        if (known !== undefined) return known;
        const marks = followers(doc);
        drawn.set(doc, marks);
        return marks;
      },
    },
  });
});
