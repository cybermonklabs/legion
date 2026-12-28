import {
  type DOMOutputSpec,
  DOMParser,
  type NodeType,
  type Node as ProseMirrorNode,
  type Schema,
  type TagParseRule,
} from "@milkdown/kit/prose/model";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { withDomAttributes } from "./dom-attributes";
import { uuidV4 } from "./uuid";

/**
 * The attribute that holds a block's id. One rule decides a duplicated id, here and in the
 * document service (`EnsureBlockIDs`): after an edit each id names one block. The block that held
 * the id before the edit keeps it, and each block the edit made - a copy, a paste, the later half
 * of a split, a block an insert wrote - gets a new one. Where the edit does not show which block
 * held the id, the first holder in document order keeps it, which is what a load of a whole tree
 * does here and what the server's settlement does there.
 *
 * A cut and the next paste or drop in the same editor is a move: that paste keeps the id a block
 * carries where its clipboard names that cut, the cut moved the id - it deleted a block it copied
 * that held the id, and fewer blocks hold it after the cut than before - no block of the document
 * holds it at the paste, and no block before it in the paste keeps it. Of the blocks the paste
 * brings, one keeps its id only where the block of the cut's copy it comes from is a block the
 * cut deleted. A cut event's clipboard carries only those blocks' ids; a clipboard serialized
 * with no cut event may carry the others' as well, and those blocks get new ones. The next paste
 * or drop of any kind, a block's handle's included, spends the cut, and an undo or a redo between
 * them does not; a later paste of the same cut, and a block copied from another document or
 * another editor, get new ids. A paste of plain text keeps an id its Markdown writes unless a
 * block of the document held that id before the paste.
 */
export const BLOCK_ID_ATTR = "blockId";
export const BLOCK_ID_DOM_ATTR = "data-block-id";

export type BlockIdGenerator = () => string;

const defaultGenerator: BlockIdGenerator = uuidV4;
let generator: BlockIdGenerator = defaultGenerator;

export function setBlockIdGenerator(next: BlockIdGenerator | null): void {
  generator = next ?? defaultGenerator;
}

export function mintBlockId(): string {
  return generator();
}

export function isIdentifiedBlockType(type: NodeType): boolean {
  const { attrs } = type.spec;
  return type.isBlock && type.name !== "doc" && attrs !== undefined && BLOCK_ID_ATTR in attrs;
}

export function isIdentifiedBlock(node: ProseMirrorNode): boolean {
  return isIdentifiedBlockType(node.type);
}

/** The id a node of `type` with `attrs` holds as a block: its `blockId` where the schema
 *  identifies `type` as a block (`isIdentifiedBlockType`) and the id is a non-empty string, else
 *  null. Every reader of a block id reads it here, so an inline node that carries the attribute,
 *  as an `html` node can, names no block. */
export function blockIdOfAttrs(
  type: NodeType,
  attrs: Readonly<Record<string, unknown>> | undefined
): string | null {
  if (!isIdentifiedBlockType(type)) return null;
  const value = attrs?.[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "" ? value : null;
}

/** The id `node` holds as a block (`blockIdOfAttrs`). */
export function blockIdOf(node: ProseMirrorNode): string | null {
  return blockIdOfAttrs(node.type, node.attrs);
}

/** Whether `node`, which is no block the schema identifies, carries a `blockId` anyway, as an
 *  inline `html` node a peer wrote can. A copy of it drops the attribute. */
export function holdsStrayBlockId(node: ProseMirrorNode): boolean {
  if (isIdentifiedBlock(node)) return false;
  const value = node.attrs[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "";
}

function readBlockId(dom: unknown): string | null {
  if (typeof dom !== "object" || dom === null || !("getAttribute" in dom)) return null;
  const value = (dom as Element).getAttribute(BLOCK_ID_DOM_ATTR);
  return value === null || value === "" ? null : value;
}

/**
 * The id `element` draws for a block: its `data-block-id` where the first of `schema`'s parse
 * rules whose tag `element` matches reads a block the schema identifies, as `blockIdOf` reads the
 * node, else null. The schema draws the attribute on those blocks alone (`withBlockIdSpec`); a
 * drawing of another kind can put it on an inline node's element.
 */
export function blockIdOfElement(element: Element, schema: Schema): string | null {
  const id = readBlockId(element);
  if (id === null) return null;
  for (const rule of DOMParser.fromSchema(schema).rules as readonly Partial<TagParseRule>[]) {
    if (rule.tag === undefined || !element.matches(rule.tag)) continue;
    const type = rule.node === undefined ? undefined : schema.nodes[rule.node];
    return type !== undefined && isIdentifiedBlockType(type) ? id : null;
  }
  return null;
}

function withDomBlockId(spec: DOMOutputSpec, blockId: string | null): DOMOutputSpec {
  return blockId === null ? spec : withDomAttributes(spec, { [BLOCK_ID_DOM_ATTR]: blockId });
}

function withParsedBlockId(rule: TagParseRule): TagParseRule {
  if (!("tag" in rule)) return rule;
  const {
    getAttrs,
    attrs: staticAttrs,
    ...rest
  } = rule as TagParseRule & {
    getAttrs?: (dom: HTMLElement) => Record<string, unknown> | false | null;
    attrs?: Record<string, unknown>;
  };
  return {
    ...rest,
    getAttrs: (dom: HTMLElement) => {
      const base = getAttrs ? getAttrs(dom) : (staticAttrs ?? null);
      if (base === false) return false;
      return { ...(base ?? {}), [BLOCK_ID_ATTR]: readBlockId(dom) };
    },
  } as TagParseRule;
}

/**
 * `spec` with a `blockId` attribute. A block of the spec draws its id as `data-block-id` and its
 * parse rules read it back; an inline node of the spec keeps the attribute a peer writes, but
 * draws none and reads none, since it holds no block id (`blockIdOf`).
 */
export function withBlockIdSpec(spec: NodeSchema): NodeSchema {
  const toDOM = spec.toDOM;
  return {
    ...spec,
    attrs: { ...(spec.attrs ?? {}), [BLOCK_ID_ATTR]: { default: null } },
    parseDOM: spec.inline === true ? spec.parseDOM : spec.parseDOM?.map(withParsedBlockId),
    toDOM: toDOM ? (node) => withDomBlockId(toDOM(node), blockIdOf(node)) : undefined,
  };
}

export const BLOCK_ID_NODES = [
  "code_block",
  "frontmatter",
  "paragraph",
  "heading",
  "blockquote",
  "bullet_list",
  "ordered_list",
  "list_item",
  "hr",
  "html",
  "table",
  "table_header_row",
  "table_row",
  "table_cell",
  "table_header",
  "footnote_definition",
] as const;

export function withBlockIds(
  doc: ProseMirrorNode,
  mint: BlockIdGenerator = mintBlockId
): ProseMirrorNode {
  const seen = new Set<string>();
  let changed = false;
  const visit = (node: ProseMirrorNode): ProseMirrorNode => {
    let attrs = node.attrs;
    if (isIdentifiedBlock(node)) {
      const id = blockIdOf(node);
      if (id === null || seen.has(id)) {
        attrs = { ...attrs, [BLOCK_ID_ATTR]: mint() };
        changed = true;
      }
      seen.add(attrs[BLOCK_ID_ATTR] as string);
    }
    if (node.isLeaf) {
      return attrs === node.attrs ? node : node.type.create(attrs, null, node.marks);
    }
    const children: ProseMirrorNode[] = [];
    let childChanged = false;
    node.forEach((child) => {
      const next = visit(child);
      if (next !== child) childChanged = true;
      children.push(next);
    });
    if (attrs === node.attrs && !childChanged) return node;
    return node.type.create(attrs, children, node.marks);
  };
  const result = visit(doc);
  return changed ? result : doc;
}
