// Apart from ./block-pointers, which reads no document, so that module loads no editor stack.
import { parseCanonicalBlockReference } from "@legion/contracts/dispatch-block-ref";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockTypeSchema } from "./block-schema";
import { blockIdOf } from "./editor/schema/block-ids";

// The first holder of a repeated id is the block, as the document service reads it.
export function findBlock(
  doc: ProseMirrorNode,
  id: string
): { node: ProseMirrorNode; pos: number } | null {
  let found: { node: ProseMirrorNode; pos: number } | null = null;
  doc.descendants((node, pos) => {
    if (found !== null) {
      return false;
    }
    if (blockIdOf(node) !== id) {
      return true;
    }
    found = { node, pos };
    return false;
  });
  return found;
}

// A retype from another type may narrow `targets`, so only a value the command introduces is
// refused; a pointer to a block `doc` lacks is accepted, as the service accepts one.
export function blockPointerRefusal(
  doc: ProseMirrorNode,
  type: BlockTypeSchema,
  // The block as it stands before the command, or null for one the command inserts.
  prior: ProseMirrorNode | null,
  attrs: Readonly<Record<string, unknown>>,
  // The document's unversioned reference; without one nothing is refused here, since only a
  // pointer into this document can be checked against its blocks.
  documentRef: string | undefined
): string | undefined {
  if (documentRef === undefined) {
    return undefined;
  }
  const block = prior === null ? null : blockIdOf(prior);
  const held: Readonly<Record<string, unknown>> =
    prior !== null && prior.type.name === type.name ? prior.attrs : {};
  for (const name of Object.keys(attrs).sort()) {
    const targets = type.attributes[name]?.targets ?? [];
    const values = attrs[name];
    if (
      type.attributes[name]?.kind !== "block[]" ||
      targets.length === 0 ||
      !Array.isArray(values)
    ) {
      continue;
    }
    const heldValues: unknown = held[name];
    for (const value of values as readonly string[]) {
      const reference = parseCanonicalBlockReference(value);
      if (
        reference === undefined ||
        value.slice(0, value.indexOf("#")) !== documentRef ||
        (Array.isArray(heldValues) && heldValues.includes(value))
      ) {
        continue;
      }
      const target = findBlock(doc, reference.block)?.node.type.name;
      if (target !== undefined && !targets.includes(target)) {
        const at = block === null ? "" : ` #${block}`;
        return `typed block ${JSON.stringify(type.name)}${at} attribute ${JSON.stringify(name)} points at ${value}, a ${JSON.stringify(target)} block; it points only at ${targets.join(", ")}`;
      }
    }
  }
  return undefined;
}
