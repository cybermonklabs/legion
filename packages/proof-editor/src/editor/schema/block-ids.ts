import type {
  DOMOutputSpec,
  NodeType,
  Node as ProseMirrorNode,
  TagParseRule,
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
 * holds it at the paste, and no block before it in the paste carries it. Each block of the cut's
 * clipboard carries its id only where the cut deleted that block. The next paste or drop of any
 * kind, a block's handle's included, spends the cut, and an undo or a redo between them does not;
 * a later paste of the same cut, and a block copied from another document or another editor, get
 * new ids. A paste of plain text keeps an id its Markdown writes unless a block of the document
 * held that id before the paste.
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

export function blockIdOf(node: ProseMirrorNode): string | null {
  const value = node.attrs[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "" ? value : null;
}

function readBlockId(dom: unknown): string | null {
  if (typeof dom !== "object" || dom === null || !("getAttribute" in dom)) return null;
  const value = (dom as Element).getAttribute(BLOCK_ID_DOM_ATTR);
  return value === null || value === "" ? null : value;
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

export function withBlockIdSpec(spec: NodeSchema): NodeSchema {
  const toDOM = spec.toDOM;
  return {
    ...spec,
    attrs: { ...(spec.attrs ?? {}), [BLOCK_ID_ATTR]: { default: null } },
    parseDOM: spec.parseDOM?.map(withParsedBlockId),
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
