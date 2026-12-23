/**
 * Which blocks a typed block's content takes, as data, with no editor stack: the content
 * expression its node spec takes (`typedBlockContent`, which `./block-schema` builds the editor's
 * node from), read as a sequence of node types, and a check of a block's children against it as
 * the editor builds the block (`contentFits`). A host that draws a body's words with no parse
 * (the web app's held text) reads through it which typed blocks the read-only parse draws as text
 * because their content breaks their rule (`remarkReadOnlyDirectives`).
 */
import type { BlockSchema, BlockTypeSchema } from "@legion/contracts";

/**
 * The typed blocks `schema` declares that a block of `parent` admits after its own content: each
 * type whose `parents` name it, in the schema's order (pmdoc's TypedContent). A type naming
 * parents is in no node group, so it stands only there.
 */
export function admittedAfterContent(schema: BlockSchema, parent: string): string[] {
  return schema.types
    .filter((type) => type.parents?.includes(parent) === true)
    .map((type) => type.name);
}

/**
 * The ProseMirror content expression of `type`: its own content rule, then any number of each
 * type it admits after that content (`admittedAfterContent`), so `ask`'s `paragraph+ bullet_list?`
 * reads `paragraph+ bullet_list? reading*`.
 */
export function typedBlockContent(type: BlockTypeSchema, admitted: readonly string[]): string {
  return [type.content, ...admitted.map((name) => `${name}*`)].join(" ");
}

/**
 * The node types of the editor's `block` group other than the typed blocks, whose nodes the
 * editor's presets declare. A typed block naming no `parents` joins the group too
 * (`typedBlockSpec`). The read-only suite holds this list to the group of the schema the parse
 * builds.
 */
export const BLOCK_GROUP_NODES: readonly string[] = [
  "paragraph",
  "heading",
  "blockquote",
  "code_block",
  "hr",
  "bullet_list",
  "ordered_list",
  "table",
  "footnote_definition",
  "frontmatter",
];

/** One term of a content expression: the node types it takes, and how many of them. */
interface ContentTerm {
  readonly types: ReadonlySet<string>;
  readonly min: number;
  readonly max: number;
}

const TERM = /^([a-z_]+)([+*?]?)$/;

/** The terms of the content expression of the typed block `type` of `schema`. */
function contentTerms(schema: BlockSchema, type: BlockTypeSchema): ContentTerm[] {
  const expression = typedBlockContent(type, admittedAfterContent(schema, type.name));
  return expression.split(" ").map((token) => {
    const term = TERM.exec(token);
    if (term === null) {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} has a content term this reader does not read: ${JSON.stringify(token)}`
      );
    }
    const [, name, quantifier] = term;
    const types =
      name === "block"
        ? new Set([
            ...BLOCK_GROUP_NODES,
            ...schema.types
              .filter((candidate) => (candidate.parents?.length ?? 0) === 0)
              .map((candidate) => candidate.name),
          ])
        : new Set([name]);
    return {
      max: quantifier === "" || quantifier === "?" ? 1 : Number.POSITIVE_INFINITY,
      min: quantifier === "" || quantifier === "+" ? 1 : 0,
      types,
    };
  });
}

/**
 * Whether the editor builds the typed block `name` of `schema` around children of the node types
 * `children`, in their order, as `NodeType.createAndFill` builds it (the read-only parse's
 * `fitsContentRule`): the children must follow the block's content expression, though the editor
 * fills the nodes the expression asks for before the first child and after the last, never
 * between two. A type `schema` does not declare takes anything.
 */
export function contentFits(
  schema: BlockSchema,
  name: string,
  children: readonly string[]
): boolean {
  const type = schema.types.find((candidate) => candidate.name === name);
  if (type === undefined) return true;
  const terms = contentTerms(schema, type);
  // Each state is a term's index and how many children it has taken, at most 2, as no term asks
  // for more than one; before the first child, filled nodes may have taken each term's least.
  let states = closed(
    terms,
    terms.map((term, index) => [index, term.min] as const)
  );
  for (const child of children) {
    const next: (readonly [number, number])[] = [];
    for (const [index, taken] of states) {
      const term = terms[index];
      if (term !== undefined && taken < term.max && term.types.has(child)) {
        next.push([index, Math.min(taken + 1, 2)]);
      }
    }
    states = closed(terms, next);
    if (states.length === 0) return false;
  }
  return true;
}

/** `states` with each state that follows from one of them with no child taken: the next term,
 *  once a term has taken its least. */
function closed(
  terms: readonly ContentTerm[],
  states: readonly (readonly [number, number])[]
): (readonly [number, number])[] {
  const all = [...states];
  for (let at = 0; at < all.length; at += 1) {
    const [index, taken] = all[at];
    const term = terms[index];
    if (term === undefined || taken < term.min) continue;
    if (!all.some(([other, count]) => other === index + 1 && count === 0)) {
      all.push([index + 1, 0]);
    }
  }
  return all;
}
