import type { Schema } from "@milkdown/prose/model";
import { type BlockSchema, typedBlockRefusal, validateBlockSchema } from "./block-schema.js";
import { type MdastNode, remarkDecideTypedBlocks } from "./typed-block-drawing.js";

function clientAttributes(
  blockSchema: BlockSchema,
  node: MdastNode
): Record<string, string> | undefined {
  const type = blockSchema.types.find((candidate) => candidate.name === node.name);
  if (type === undefined) {
    throw new Error(`no block type for the accepted directive ":::${node.name ?? ""}"`);
  }
  if (node.attributes === undefined) return undefined;
  return Object.fromEntries(
    Object.entries(node.attributes).filter(([name]) => type.attributes[name]?.server !== true)
  );
}

function dropServerAttributes(nodes: MdastNode[], blockSchema: BlockSchema): void {
  for (const node of nodes) {
    if (node.type === "containerDirective") node.attributes = clientAttributes(blockSchema, node);
    if (node.children !== undefined) dropServerAttributes(node.children, blockSchema);
  }
}

function acceptedTypedBlock(blockSchema: BlockSchema | undefined, written = false) {
  return (node: MdastNode): boolean =>
    blockSchema !== undefined && typedBlockRefusal(blockSchema, node, written) === undefined;
}

export function remarkReadOnlyDirectives(
  blockSchema: BlockSchema | undefined,
  schema: Schema,
  keepsServerAttributes = false
) {
  if (blockSchema !== undefined) validateBlockSchema(blockSchema);
  const decide = remarkDecideTypedBlocks(schema, acceptedTypedBlock(blockSchema));
  return (tree: MdastNode, file: { toString(): string }): void => {
    decide(tree, file);
    if (!keepsServerAttributes && blockSchema !== undefined && tree.children !== undefined) {
      dropServerAttributes(tree.children, blockSchema);
    }
  };
}

export function remarkLiveTypedBlocks(
  blockSchema: BlockSchema,
  getSchema: () => Schema,
  written = false
) {
  validateBlockSchema(blockSchema);
  let decide: ReturnType<typeof remarkDecideTypedBlocks> | undefined;
  return (tree: MdastNode, file: { toString(): string }): void => {
    decide ??= remarkDecideTypedBlocks(getSchema(), acceptedTypedBlock(blockSchema, written));
    decide(tree, file);
  };
}
