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
 * Every question block of `tree`, the one parser's mdast tree, in document order, the first of each
 * id: each container directive of a type the block schema says waits on a person
 * (`waits_on_person`), with the id its opening line names. Code, front matter and raw HTML hold no
 * directive nodes, so an example written there declares nothing. `copiedFrom` is the uuid the
 * block's `copied_from` names, in its canonical lower-case spelling, or "" where it names none.
 */
export function readAskBlocks(tree: AskBlockTree, schema: BlockSchema): AskBlock[] {
  const waiting = new Set(
    schema.types.filter((type) => type.waits_on_person === true).map((type) => type.name)
  );
  const blocks: AskBlock[] = [];
  const seen = new Set<string>();
  const visit = (node: AskBlockTree): void => {
    if (node.type === "containerDirective" && waiting.has(node.name ?? "")) {
      const id = node.attributes?.id;
      if (typeof id === "string" && id !== "" && !seen.has(id)) {
        seen.add(id);
        blocks.push({ id, copiedFrom: canonicalUuid(node.attributes?.copied_from) });
      }
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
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
