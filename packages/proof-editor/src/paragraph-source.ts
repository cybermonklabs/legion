import type { Node } from "@milkdown/kit/prose/model";

export function paragraphSource(node: Node): string | undefined {
  if (node.type.name !== "paragraph") return undefined;
  const source = node.textContent.trim();
  if (source === "") return undefined;
  let plain = true;
  node.forEach((part) => {
    if (
      !part.isText ||
      part.marks.some(
        ({ type, attrs }) =>
          type.name !== "proofAuthored" &&
          type.name !== "proofComment" &&
          (type.name !== "link" || attrs.href !== source || attrs.title != null)
      )
    )
      plain = false;
  });
  return plain ? source : undefined;
}
