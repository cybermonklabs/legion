import type { BlockSchema } from "./block-schema.js";

export interface AskBlock {
  readonly id: string;
  readonly copiedFrom: string;
}

/** The fields the ask-block reader uses from the one Markdown parser's tree. */
export interface AskBlockTree {
  readonly type: string;
  readonly name?: string;
  readonly attributes?: Readonly<Record<string, string | null | undefined>>;
  readonly children?: readonly AskBlockTree[];
}

/**
 * Every question block node of `tree`, the one parser's mdast tree, in document order: each
 * container directive of a type the block schema says waits on a person (`waits_on_person`),
 * whatever id its opening line names, an id named twice and no id at all among them. Code, front
 * matter and raw HTML hold no directive nodes, so an example written there declares nothing.
 * `readAskBlocks` reads its blocks here; a reader that needs more of a block than its id - every
 * attribute its opening line writes, where it stands, or a block a write has not given an id yet -
 * reads the nodes, so which node is a question block is decided here alone.
 */
export function askBlockNodes<Node extends AskBlockTree & { readonly children?: readonly Node[] }>(
  tree: Node,
  schema: BlockSchema
): Node[] {
  const waiting = new Set(
    schema.types.filter((type) => type.waits_on_person === true).map((type) => type.name)
  );
  const nodes: Node[] = [];
  const visit = (node: Node): void => {
    if (node.type === "containerDirective" && waiting.has(node.name ?? "")) nodes.push(node);
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  return nodes;
}

/**
 * Every question block of `tree`, the one parser's mdast tree, in document order, the first of each
 * id (`askBlockNodes`), with the id its opening line names; a block that names none is left out.
 * `copiedFrom` is the uuid the block's `copied_from` names, in its canonical lower-case spelling, or
 * "" where it names none.
 */
export function readAskBlocks(tree: AskBlockTree, schema: BlockSchema): AskBlock[] {
  const blocks: AskBlock[] = [];
  const seen = new Set<string>();
  for (const node of askBlockNodes(tree, schema)) {
    const id = node.attributes?.id;
    if (typeof id === "string" && id !== "" && !seen.has(id)) {
      seen.add(id);
      blocks.push({ id, copiedFrom: canonicalUuid(node.attributes?.copied_from) });
    }
  }
  return blocks;
}

/** The forms Go's uuid.Parse reads: the 36-character form, inside braces or after `urn:uuid:`,
 *  and the 32 hex digits alone. */
const UUID_FORMS = [
  /^([0-9a-f]{8})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{12})$/i,
  /^urn:uuid:([0-9a-f]{8})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{12})$/i,
  /^\{([0-9a-f]{8})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{4})-([0-9a-f]{12})\}$/i,
  /^([0-9a-f]{8})([0-9a-f]{4})([0-9a-f]{4})([0-9a-f]{4})([0-9a-f]{12})$/i,
];

function canonicalUuid(value: string | null | undefined): string {
  if (typeof value !== "string") return "";
  for (const form of UUID_FORMS) {
    const parts = form.exec(value);
    if (parts !== null) return parts.slice(1).join("-").toLowerCase();
  }
  return "";
}
