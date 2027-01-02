import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { sameAttributes, withChildren } from "./copies.js";
import type { Range } from "./matches.js";
import { climbed, Remains, type Unplaced } from "./placing.js";
import type { Run } from "./run.js";
import { shapeRefusal, typedBlockOf } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

export type Joining =
  | {
      readonly is: "placed";
      readonly next: ProseMirrorNode;
      readonly shortened: ReadonlySet<ProseMirrorNode>;
    }
  | { readonly is: "empties a typed block" }
  | Unplaced;

export function joined(
  run: Run,
  doc: ProseMirrorNode,
  { from, to }: Range,
  line: Nodes = []
): Joining {
  const $from = doc.resolve(from);
  const $to = doc.resolve(to);
  const { parent: left } = $from;
  const { parent: right } = $to;
  const before = left.content.cut(0, $from.parentOffset);
  const behind = right.content.cut($to.parentOffset);
  if (!$from.sameParent($to) && left.type === right.type && !sameAttributes(left, right)) {
    const { paragraph } = doc.type.schema.nodes;
    const between = line.length === 0 ? [] : [paragraph.create(null, [...line])];
    return climbed(run, doc, { from, to }, between, {
      before: before.size === 0 ? [] : [left.copy(before)],
      after: behind.size === 0 ? [] : [right.copy(behind)],
    });
  }
  const depth = Math.min($from.sharedDepth(to), $from.depth - 1);
  const remains = new Remains();
  let first = left.copy(before.append(Fragment.fromArray([...line])).append(behind));
  for (let above = $from.depth - 1; above > depth; above--) {
    const holder = $from.node(above);
    const children = [...holder.children.slice(0, $from.index(above)), first];
    first = remains.kept(holder, holder.copy(Fragment.fromArray(children)));
  }
  let rest: Nodes = [];
  for (let above = $to.depth - 1; above > depth; above--) {
    const holder = $to.node(above);
    rest = remains.of(holder, [...rest, ...holder.children.slice($to.index(above) + 1)]);
    if (rest.length === 0 && typedBlockOf(holder.type)) return { is: "empties a typed block" };
  }
  const holder = depth === 0 ? undefined : $from.before(depth);
  const next = withChildren(doc, holder, (children) => [
    ...children.slice(0, $from.index(depth)),
    first,
    ...rest,
    ...children.slice($to.index(depth) + 1),
  ]);
  if (holder !== undefined) {
    remains.kept($from.node(depth), next.nodeAt(holder) as ProseMirrorNode);
  }
  const refusal = shapeRefusal(doc, next);
  return refusal === undefined
    ? { is: "placed", next, shortened: remains.shortened }
    : { is: "misshapen", refusal };
}
