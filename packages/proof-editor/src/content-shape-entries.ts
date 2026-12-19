/**
 * The manifest's content capability (`content_versions`) as the browser reads it: for each node
 * type, the wider content rules a node of that type may hold beside its own, from which schema
 * version a build reads such a node and from which, if any, it may create one. It loads no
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

/** Every content rule, which keys an entry; `validateBlockSchema` refuses any other key. */
const RULES: Record<BlockContentRule, true> = {
  "paragraph+": true,
  "block+": true,
  "paragraph+ bullet_list?": true,
};

function isContentRule(key: string): key is BlockContentRule {
  return Object.hasOwn(RULES, key);
}

const shapesOf = new WeakMap<BlockSchema, ReadonlyMap<string, readonly ContentShape[]>>();

/** The content shapes `blockSchema` declares, by node type, from its `types[]` and `nodes[]`. */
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
  shapesOf.set(blockSchema, shapes);
  return shapes;
}

/** Whether an editor of schema version `version` may create `shape`: never while its
 *  `createFrom` is null, whatever the version. */
export function shapeCreatable(version: number, shape: ContentShape): boolean {
  return shape.createFrom !== null && shape.createFrom <= version;
}

/**
 * Whether children named `children`, in order, follow the content rule `rule` and then the
 * types `admitted` after it, as a typed block's content expression reads them
 * (`typedBlockContent`: `paragraph+ bullet_list? reading*`). `block+` takes children of the
 * `block` group, which `inBlock` answers by name, and the admitted types in any order, as the
 * document service reads a decision's (pmdoc `TypedContent`).
 */
export function followsContentRule(
  rule: BlockContentRule,
  children: readonly string[],
  admitted: readonly string[],
  inBlock: (name: string) => boolean
): boolean {
  if (rule === "block+") {
    return (
      children.length > 0 && children.every((name) => inBlock(name) || admitted.includes(name))
    );
  }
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
