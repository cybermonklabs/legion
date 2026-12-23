import type { Fragment, NodeType, Schema } from "@milkdown/prose/model";

export function relaxAskContentCheck(schema: Schema): void {
  const parentsOf = (type: NodeType) => (type.spec.parents as readonly string[] | undefined) ?? [];
  const relaxed = new Set(Object.values(schema.nodes).flatMap(parentsOf));
  relaxed.add("ask");
  for (const name of relaxed) {
    const parent = schema.nodes[name];
    if (parent === undefined) continue;
    parent.validContent = (content: Fragment): boolean => {
      if (content.childCount === 0) return false;
      for (let index = 0; index < content.childCount; index++) {
        const child = content.child(index);
        if (!child.type.isInGroup("block") && !parentsOf(child.type).includes(name)) return false;
        if (!parent.allowsMarks(child.marks)) return false;
      }
      return true;
    };
  }
}
