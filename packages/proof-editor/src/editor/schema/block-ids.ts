/**
 * Stable block identity.
 *
 * Every block node carries a `blockId` attribute: a uuid minted when the block is
 * created and kept through edits, moves, splits (the first half keeps the id, the
 * second half gets a new one) and merges. The id renders to the DOM as
 * `data-block-id` and travels through collaboration as an ordinary Yjs element
 * attribute; it is never written to markdown. Hosts use it to point at a block -
 * deep links, anchors, references - without quoting its text.
 *
 * The attribute is named `blockId`, not `id`: Milkdown's heading already has an
 * `id` attribute (its anchor slug, regenerated from the heading text).
 *
 * Minting happens in two places. The browser editor stamps blocks created by
 * local transactions in an `appendTransaction` plugin, and when a local edit leaves
 * one id on two blocks (a paste, a drop or an insert of a copy) the block that held
 * the id before the edit keeps it and the other gets a new one; remote (y-prosemirror)
 * transactions are left alone, since the peer that created the block stamped it,
 * and a document loaded from the server carries whatever ids the server gave it.
 * The headless engine stamps everything `parseMarkdown` produces (`withBlockIds`).
 */
import { uuidV4 } from "@legion/contracts/ids";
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

export const BLOCK_ID_ATTR = "blockId";
export const BLOCK_ID_DOM_ATTR = "data-block-id";

export type BlockIdGenerator = () => string;

const defaultGenerator: BlockIdGenerator = uuidV4;
let generator: BlockIdGenerator = defaultGenerator;

/** Replaces the id generator so proof-editor tests can use a deterministic one. */
export function setBlockIdGenerator(next: BlockIdGenerator | null): void {
  generator = next ?? defaultGenerator;
}

export function mintBlockId(): string {
  return generator();
}

/** True for a node that carries a block id: every block node except the document root. */
export function isIdentifiedBlock(node: ProseMirrorNode): boolean {
  return node.isBlock && node.type.name !== "doc" && BLOCK_ID_ATTR in (node.type.spec.attrs ?? {});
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

/** Adds `data-block-id` to a DOMOutputSpec without disturbing the rest of it. */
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

/** Extends a block NodeSchema with the `blockId` attribute and its DOM round-trip. */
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

/**
 * Every block schema is re-registered with `blockId`, including the upstream
 * code-block and frontmatter schemas the consumer imports.
 */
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

/** A copy of `doc` with every block identified; the input is returned unchanged when nothing is missing. */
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
