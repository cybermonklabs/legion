import {
  type DOMOutputSpec,
  Fragment,
  type NodeType,
  type Node as ProseMirrorNode,
  type TagParseRule,
} from "@milkdown/kit/prose/model";
import type { NodeSchema } from "@milkdown/kit/transformer";
import { withDomAttributes } from "./dom-attributes";
import { uuidV4 } from "./uuid";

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

export function blockIdOfAttrs(
  type: NodeType,
  attrs: Readonly<Record<string, unknown>> | undefined
): string | null {
  if (!isIdentifiedBlockType(type)) return null;
  const value = attrs?.[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "" ? value : null;
}

export function blockIdOf(node: ProseMirrorNode): string | null {
  return blockIdOfAttrs(node.type, node.attrs);
}

export function holdsStrayBlockId(node: ProseMirrorNode): boolean {
  if (isIdentifiedBlock(node)) return false;
  const value = node.attrs[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "";
}

export function withKeptIds(fragment: Fragment, keeps: (id: string) => boolean): Fragment {
  let changed = false;
  const nodes: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    const id = blockIdOf(node);
    const lost = holdsStrayBlockId(node) || (id !== null && !keeps(id));
    const content = withKeptIds(node.content, keeps);
    if (!lost && content === node.content) {
      nodes.push(node);
      return;
    }
    changed = true;
    nodes.push(
      lost
        ? node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: null }, content, node.marks)
        : node.copy(content)
    );
  });
  return changed ? Fragment.from(nodes) : fragment;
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
