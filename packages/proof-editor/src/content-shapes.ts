/**
 * The ProseMirror half of the content capability (`./content-shape-entries.ts`): which off-rule
 * content the editor's schema builds, which it refuses to create, and which blocks hold it. The
 * display entry loads it through `./proof-schema.ts` and `./block-schema.ts`, so it loads no
 * collaboration module.
 */

import type { BlockSchema } from "@legion/contracts";
import type {
  Attrs,
  Fragment,
  NodeType,
  Node as ProseMirrorNode,
  ResolvedPos,
  Schema,
} from "@milkdown/prose/model";
import {
  type ContentShape,
  contentShapes,
  followsContentRule,
  heldContentShape,
  keptContentShape,
} from "./content-shape-entries";

/** What `relaxContentChecks` keeps in `schema.cached`: the types it relaxed, the content shapes
 *  the block schema declares, and that block schema. */
interface Descriptor {
  readonly relaxed: ReadonlySet<string>;
  readonly shapes: ReadonlyMap<string, readonly ContentShape[]>;
  readonly blockSchema: BlockSchema | undefined;
}

const DESCRIPTOR = "legionContentShapes";

function descriptorOf(schema: Schema): Descriptor | undefined {
  return schema.cached[DESCRIPTOR] as Descriptor | undefined;
}

/** The block schema `schema`'s editor was built from (`relaxContentChecks`), or undefined for an
 *  editor of none. */
export function blockSchemaOf(schema: Schema): BlockSchema | undefined {
  return descriptorOf(schema)?.blockSchema;
}

/** Whether `node`'s content breaks its type's own content rule, which every command, input rule,
 *  paste and Markdown build of the editor holds to (`contentMatch`). */
export function breaksBaseRule(node: ProseMirrorNode): boolean {
  return !node.type.contentMatch.matchFragment(node.content)?.validEnd;
}

function parentsOf(type: NodeType): readonly string[] {
  return (type.spec.parents as readonly string[] | undefined) ?? [];
}

/** Whether the node type named `name` is of `schema`'s `block` group. */
function inBlockGroup(schema: Schema): (name: string) => boolean {
  return (name) => schema.nodes[name]?.isInGroup("block") ?? false;
}

/** Whether `content`, the children of a node of `type`, follows `shape`'s rule, with the types
 *  `type` admits after its content, and holds no mark `type` disallows. */
function followsShape(type: NodeType, shape: ContentShape, content: Fragment): boolean {
  const { nodes } = type.schema;
  const admitted = Object.values(nodes)
    .filter((other) => parentsOf(other).includes(type.name))
    .map((other) => other.name);
  const names: string[] = [];
  for (let index = 0; index < content.childCount; index++) {
    const child = content.child(index);
    if (!type.allowsMarks(child.marks)) return false;
    names.push(child.type.name);
  }
  return followsContentRule(shape.rule, names, admitted, inBlockGroup(type.schema));
}

/**
 * Makes `schema`'s nodes accept, as content, what the document service accepts in them, so
 * y-prosemirror builds a node another writer stored rather than deleting it, with all its text,
 * from the shared document when `createChecked` throws:
 *
 * - The `ask` node, and every node a typed block's `parents` name (a `decision`, which its
 *   readings close): at least one child, each of the schema's `block` group (the server's block
 *   node types, pmdoc's `isBlockNodeType`, and the typed blocks that name no parents) or of a type
 *   the node admits after its own content (pmdoc's `TypedContent`), in any order, and no mark the
 *   node disallows. Two collaborators' concurrent edits (two option lists, a paragraph landing
 *   after a reading another writer added at the same place) can leave such a node off its rule.
 * - Each node type that `blockSchema`'s `content_versions` give a wider rule: its own rule, or
 *   that wider rule, with the types it admits after its content.
 *
 * Only `validContent` changes, which is what `createChecked`, a step's own check and `Node.check`
 * read. `contentMatch` keeps the type's own rule (`typedBlockContent`), which is a wider rule only
 * where the editor creates it, so every command, input rule, paste, drop from outside the view and
 * Markdown build (`createAndFill`) still refuses to make a wider content the editor does not
 * create; a drag that copies inside the view drops the view's own slice unparsed, which can copy a
 * block that holds it. The descriptor goes in `schema.cached`, where the rest of this module reads
 * it.
 */
export function relaxContentChecks(schema: Schema, blockSchema?: BlockSchema): void {
  const relaxed = new Set(Object.values(schema.nodes).flatMap(parentsOf));
  relaxed.add("ask");
  for (const name of relaxed) {
    const parent = schema.nodes[name];
    if (parent === undefined) continue;
    parent.validContent = (content: Fragment): boolean => {
      if (content.childCount === 0) return false;
      for (let index = 0; index < content.childCount; index++) {
        const child = content.child(index);
        if (!child.type.isInGroup("block") && !parentsOf(child.type).includes(name)) return false;
        if (!parent.allowsMarks(child.marks)) return false;
      }
      return true;
    };
  }
  const shapes: ReadonlyMap<string, readonly ContentShape[]> =
    blockSchema === undefined ? new Map() : contentShapes(blockSchema);
  for (const [name, typeShapes] of shapes) {
    const type = schema.nodes[name];
    if (type === undefined || relaxed.has(name)) continue;
    const base = type.validContent.bind(type);
    type.validContent = (content: Fragment): boolean =>
      base(content) || typeShapes.some((shape) => followsShape(type, shape, content));
    relaxed.add(name);
  }
  const descriptor: Descriptor = { relaxed, shapes, blockSchema };
  schema.cached[DESCRIPTOR] = descriptor;
}

/**
 * Whether a read that is no write keeps a node of `type` around `content` (Markdown children as
 * `content`'s placeholders): the content breaks the type's own rule and follows the wider rule of
 * a content shape the type has.
 */
export function readsContentShape(type: NodeType, content: Fragment): boolean {
  return (
    !type.contentMatch.matchFragment(content)?.validEnd &&
    (descriptorOf(type.schema)
      ?.shapes.get(type.name)
      ?.some((shape) => followsShape(type, shape, content)) ??
      false)
  );
}

/**
 * A node of `type` around `content` with `attrs`, for a read that is no write, where Milkdown's
 * parser cannot build it (`createAndFill`) and the content follows the wider rule of a content
 * shape the type has (`readsContentShape`); undefined otherwise, where Milkdown builds it, or drops
 * it, as it does every node.
 */
export function readContentShapeNode(
  type: NodeType,
  attrs: Attrs | undefined,
  content: readonly ProseMirrorNode[]
): ProseMirrorNode | undefined {
  if (!descriptorOf(type.schema)?.shapes.has(type.name)) return undefined;
  if (type.createAndFill(attrs, content) !== null) return undefined;
  const node = type.create(attrs, content);
  return readsContentShape(type, node.content) ? node : undefined;
}

/** The names of `node`'s children, in order. */
function childNames(node: ProseMirrorNode): string[] {
  const names: string[] = [];
  node.forEach((child) => {
    names.push(child.type.name);
  });
  return names;
}

/** The content shape `node` holds that its schema reads and does not create at its block
 *  schema's version (`heldContentShape`). Undefined for every other node. */
export function heldShape(node: ProseMirrorNode): ContentShape | undefined {
  const blockSchema = blockSchemaOf(node.type.schema);
  return blockSchema === undefined
    ? undefined
    : heldContentShape(
        blockSchema,
        node.type.name,
        () => childNames(node),
        inBlockGroup(node.type.schema)
      );
}

/**
 * Whether `node` itself holds a content shape `blockSchema` declares (`keptContentShape`): its
 * children break its type's own rule in the manifest, as pmdoc's `contentElement` reads it,
 * whatever rule the editor's schema gives the type.
 */
export function keepsContentShape(blockSchema: BlockSchema, node: ProseMirrorNode): boolean {
  return (
    contentShapes(blockSchema).has(node.type.name) &&
    keptContentShape(
      blockSchema,
      node.type.name,
      () => childNames(node),
      inBlockGroup(node.type.schema)
    ) !== undefined
  );
}

/**
 * Whether `node`, or a node inside it, holds a content shape `blockSchema` declares
 * (`keepsContentShape`): what pmdoc's `ContentSince` counts above 0.
 */
export function holdsWidenedContent(blockSchema: BlockSchema, node: ProseMirrorNode): boolean {
  if (contentShapes(blockSchema).size === 0) return false;
  if (keepsContentShape(blockSchema, node)) return true;
  let found = false;
  node.descendants((child) => {
    if (found) return false;
    found = keepsContentShape(blockSchema, child);
    return !found && !child.isTextblock;
  });
  return found;
}

/**
 * The innermost node around `$pos` whose content breaks its own rule and which the schema builds
 * all the same (`relaxContentChecks`): an off-rule ask or decision, or a block holding a content
 * shape. Commands that read the node's rule (`contentMatchAt`, `canReplace`, a list key's lift)
 * throw inside it. Undefined where no such node holds `$pos`.
 */
export function offRuleAncestor($pos: ResolvedPos): ProseMirrorNode | undefined {
  const relaxed = descriptorOf($pos.doc.type.schema)?.relaxed;
  if (relaxed === undefined) return undefined;
  for (let depth = $pos.depth; depth > 0; depth--) {
    const node = $pos.node(depth);
    if (relaxed.has(node.type.name) && breaksBaseRule(node)) return node;
  }
  return undefined;
}

/** Why an editor of `blockSchema` may not create `node`: it holds a content shape the manifest's
 *  version does not create (`heldContentShape`). Undefined otherwise. */
export function uncreatableShape(
  blockSchema: BlockSchema,
  node: ProseMirrorNode
): string | undefined {
  const held = heldContentShape(
    blockSchema,
    node.type.name,
    () => childNames(node),
    inBlockGroup(node.type.schema)
  );
  if (held === undefined) return undefined;
  return `this editor cannot create ${JSON.stringify(node.type.name)} content outside its rule ${JSON.stringify(node.type.spec.content ?? "")} yet (${JSON.stringify(held.rule)} is read from version ${held.readFrom} and created from ${held.createFrom === null ? "no version" : `version ${held.createFrom}`})`;
}
