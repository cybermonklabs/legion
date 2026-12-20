/**
 * The manifest's content capability (`content_versions`) as the browser reads it: for each node
 * type, the wider content rules a node of that type may hold beside its own, from which schema
 * version a build reads such a node and from which, if any, it may create one, and the one rule
 * by which a node holds a shape the page may not create (`heldContentShape`). It loads no
 * ProseMirror, so the transport's chunk reads it too (`./held-blocks.ts`); `./content-shapes.ts`
 * is its ProseMirror half.
 */

import type { BlockContentRule, BlockSchema } from "@legion/contracts";

/** One wider content rule of a node type (`content_versions`), read from `readFrom` and created
 *  from `createFrom`, or never where that is null. */
export interface ContentShape {
  readonly node: string;
  readonly rule: BlockContentRule;
  readonly readFrom: number;
  readonly createFrom: number | null;
}

/**
 * Every content rule, which keys an entry (`validateBlockSchema` refuses any other key), by
 * width: a node whose children keep more than one wider rule of its type holds the narrowest, as
 * the document service weighs them (pmdoc's `blockContentRules`).
 */
const WIDTH: Record<BlockContentRule, number> = {
  "paragraph+": 0,
  "paragraph+ bullet_list?": 1,
  "block+": 2,
};

/** Whether `key` is a content rule, which keys a `content_versions` entry. */
export function isContentRule(key: string): key is BlockContentRule {
  return Object.hasOwn(WIDTH, key);
}

/** A list item's own content rule, as the Proof schema writes it (pmdoc's `listItemContentRule`):
 *  `list_item` is the one core node a manifest may widen (`validateBlockSchema`). */
const LIST_ITEM_RULE = "paragraph block*";

const shapesOf = new WeakMap<BlockSchema, ReadonlyMap<string, readonly ContentShape[]>>();

/** The content shapes `blockSchema` declares, by node type, from its `types[]` and `nodes[]`,
 *  narrowest first. */
export function contentShapes(
  blockSchema: BlockSchema
): ReadonlyMap<string, readonly ContentShape[]> {
  const known = shapesOf.get(blockSchema);
  if (known !== undefined) return known;
  const shapes = new Map<string, ContentShape[]>();
  for (const owner of [...blockSchema.types, ...(blockSchema.nodes ?? [])]) {
    for (const [rule, entry] of Object.entries(owner.content_versions ?? {})) {
      if (!isContentRule(rule)) continue;
      const list = shapes.get(owner.name) ?? [];
      list.push({
        node: owner.name,
        rule,
        readFrom: entry.since,
        createFrom: entry.creatable_since,
      });
      shapes.set(owner.name, list);
    }
  }
  for (const list of shapes.values())
    list.sort((left, right) => WIDTH[left.rule] - WIDTH[right.rule]);
  shapesOf.set(blockSchema, shapes);
  return shapes;
}

/** Whether an editor of schema version `version` may create `shape`: never while its
 *  `createFrom` is null, whatever the version. */
export function shapeCreatable(version: number, shape: ContentShape): boolean {
  return shape.createFrom !== null && shape.createFrom <= version;
}

/** Whether `blockSchema` declares a content shape an editor of its version may not create: only
 *  then can a block hold one (`heldContentShape`), and only then is there a block to keep. */
export function hasUncreatableShape(blockSchema: BlockSchema): boolean {
  for (const shapes of contentShapes(blockSchema).values()) {
    if (shapes.some((shape) => !shapeCreatable(blockSchema.version, shape))) return true;
  }
  return false;
}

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
 * Whether children named `children`, in order, follow the content rule `rule` and then the
 * types `admitted` after it, as a typed block's content expression reads them
 * (`typedBlockContent`: `paragraph+ bullet_list? reading*`). `block+` takes children of the
 * `block` group, which `inBlock` answers by name, and the admitted types in any order, as the
 * document service reads a decision's (pmdoc `TypedContent`); a list item's own rule takes a
 * paragraph and then children of that group.
 */
export function followsContentRule(
  rule: BlockContentRule | typeof LIST_ITEM_RULE,
  children: readonly string[],
  admitted: readonly string[],
  inBlock: (name: string) => boolean
): boolean {
  if (rule === "block+") {
    return (
      children.length > 0 && children.every((name) => inBlock(name) || admitted.includes(name))
    );
  }
  if (rule === LIST_ITEM_RULE) return children[0] === "paragraph" && children.every(inBlock);
  let at = 0;
  const run = (name: string, many: boolean): number => {
    const start = at;
    while (at < children.length && children[at] === name && (many || at === start)) at++;
    return at - start;
  };
  if (run("paragraph", true) === 0) return false;
  if (rule === "paragraph+ bullet_list?") run("bullet_list", false);
  for (const name of admitted) run(name, true);
  return at === children.length;
}

const anyBlock = (): boolean => true;

/**
 * The content shape a node of type `node`, its children named `children()` in order, holds and
 * an editor of `blockSchema` may not create: where the children break the type's own rule, the
 * narrowest shape of the type whose wider rule they keep, when its `createFrom` is above the
 * manifest's version or null; undefined for every other node. The editor declines the removal of
 * a node holding one, its writes refuse to make one, and the restore of unsent edits keeps one,
 * all by this rule (`./content-shapes.ts`, `./held-blocks.ts`). `children` is called only for a
 * type that has a shape.
 *
 * Every child counts as a block of the `block` group, which the restore cannot ask the editor's
 * schema about. A node the editor builds, or the document service stores, keeps its own rule or
 * a wider one by the true group, and there the count changes no answer. One a concurrent merge
 * leaves outside every rule is read as holding its type's `block+` shape where the type declares
 * one and the node keeps at least one child, so the restore keeps it.
 */
export function heldContentShape(
  blockSchema: BlockSchema,
  node: string,
  children: () => readonly string[]
): ContentShape | undefined {
  const shapes = contentShapes(blockSchema).get(node);
  if (shapes === undefined) return undefined;
  const own =
    node === "list_item"
      ? LIST_ITEM_RULE
      : blockSchema.types.find((type) => type.name === node)?.content;
  if (own === undefined) return undefined;
  const names = children();
  const admitted = admittedAfterContent(blockSchema, node);
  if (followsContentRule(own, names, admitted, anyBlock)) return undefined;
  const kept = shapes.find((shape) => followsContentRule(shape.rule, names, admitted, anyBlock));
  return kept !== undefined && !shapeCreatable(blockSchema.version, kept) ? kept : undefined;
}
