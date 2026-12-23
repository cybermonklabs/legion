/**
 * The blocks of the open document that a typed block's `block[]` pointers name, which only the
 * editor holds: where a block of it is (`findBlock`), and the refusal of a pointer to a block of
 * it whose type the attribute's `targets` do not allow. The values a pointer may hold are
 * `./block-pointers`', which reads no document.
 */
import { parseCanonicalBlockReference } from "@legion/contracts/dispatch-block-ref";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockTypeSchema } from "./block-schema";
import { blockIdOf } from "./editor/schema/block-ids";

/**
 * The first block of `doc` whose id is `id`, and its position, or null when no block has it. The
 * first holder of a repeated id is the block, as the document service reads it.
 */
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

/**
 * Why a command may not leave `doc` with a typed block of `type` holding the attribute values
 * `attrs`, or undefined when it may. `prior` is the block the command replaces or changes (null
 * for a new one); its id names the block in the refusal, and its attributes are the pointers
 * already held when it is of `type` too, since a retype from another type that declares the same
 * name may narrow its `targets`. A `block[]` value the command introduces - one the prior block
 * does not already hold in that attribute - is refused when it names a block of `doc` whose type
 * the attribute's `targets` do not allow. A pointer names a block of `doc` when its document is
 * `documentRef`, the document's unversioned reference; without one nothing is refused here. A
 * pointer to a block `doc` lacks is accepted, as the service accepts one to an absent block.
 */
export function blockPointerRefusal(
  doc: ProseMirrorNode,
  type: BlockTypeSchema,
  prior: ProseMirrorNode | null,
  attrs: Readonly<Record<string, unknown>>,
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
