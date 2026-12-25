import type { Ctx } from "@milkdown/kit/ctx";
import type {
  DOMOutputSpec,
  Node as ProseMirrorNode,
  TagParseRule,
} from "@milkdown/kit/prose/model";
import type { NodeSchema } from "@milkdown/kit/transformer";
import type { $NodeSchema } from "@milkdown/kit/utils";
import {
  blockquoteSchema,
  bulletListSchema,
  headingSchema,
  hrSchema,
  htmlSchema,
  orderedListSchema,
  paragraphSchema,
} from "@milkdown/preset-commonmark";
import {
  extendListItemSchemaForTask,
  footnoteDefinitionSchema,
  tableCellSchema,
  tableHeaderRowSchema,
  tableHeaderSchema,
  tableRowSchema,
  tableSchema,
} from "@milkdown/preset-gfm";
import { codeBlockSchemaExt } from "proof-sdk-upstream/src/editor/schema/code-block-ext";
import { frontmatterSchema } from "proof-sdk-upstream/src/editor/schema/frontmatter";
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

export function isIdentifiedBlock(node: ProseMirrorNode): boolean {
  return node.isBlock && node.type.name !== "doc" && BLOCK_ID_ATTR in node.type.spec.attrs!;
}

export function blockIdOf(node: ProseMirrorNode): string | null {
  const value = node.attrs[BLOCK_ID_ATTR];
  return typeof value === "string" && value !== "" ? value : null;
}

export function textblockWithId(
  doc: ProseMirrorNode,
  blockId: string
): { base: number; block: ProseMirrorNode } | null {
  let found: { base: number; block: ProseMirrorNode } | null = null;
  doc.descendants((node, pos) => {
    if (found !== null || !node.isBlock) return false;
    if (!node.isTextblock) return true;
    if (blockIdOf(node) === blockId) found = { base: pos + 1, block: node };
    return false;
  });
  return found;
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

function extend<T extends string>(schema: $NodeSchema<T>): $NodeSchema<T> {
  return schema.extendSchema((prev) => (ctx: Ctx) => withBlockIdSpec(prev(ctx)));
}

export const blockIdSchemas = [
  codeBlockSchemaExt,
  frontmatterSchema,
  paragraphSchema,
  headingSchema,
  blockquoteSchema,
  bulletListSchema,
  orderedListSchema,
  extendListItemSchemaForTask,
  hrSchema,
  htmlSchema,
  tableSchema,
  tableHeaderRowSchema,
  tableRowSchema,
  tableCellSchema,
  tableHeaderSchema,
  footnoteDefinitionSchema,
].map(extend);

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
