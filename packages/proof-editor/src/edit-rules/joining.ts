import { Fragment, type Node as ProseMirrorNode, type ResolvedPos } from "@milkdown/prose/model";
import { Transform } from "@milkdown/prose/transform";
import { sameAttributes, withChildren } from "./copies.js";
import type { Cause } from "./messages.js";
import { outsideSchema, shapeRefusal, typedBlockOf } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

const ROWS: ReadonlySet<string> = new Set(["table_header_row", "table_row"]);

const HOLDS_WHAT_REMAINS: ReadonlySet<string> = new Set([
  "blockquote",
  "bullet_list",
  "doc",
  "footnote_definition",
  "list_item",
  "ordered_list",
]);

export type Cut =
  | {
      readonly is: "cut";
      readonly doc: ProseMirrorNode;
      readonly shortened: ReadonlySet<ProseMirrorNode>;
    }
  | { readonly is: "empties a typed block" }
  | { readonly is: "misshapen"; readonly refusal: Cause };

class Cutting {
  readonly #doc: ProseMirrorNode;
  readonly #from: ResolvedPos;
  readonly #to: ResolvedPos;
  readonly #depth: number;
  #shortened = new Set<ProseMirrorNode>();
  #emptiesTypedBlock = false;

  constructor(doc: ProseMirrorNode, from: number, to: number) {
    this.#doc = doc;
    this.#from = doc.resolve(from);
    this.#to = doc.resolve(to);
    this.#depth = this.#from.sharedDepth(to);
  }

  cut(): Cut {
    const { parent: left } = this.#from;
    const { parent: right } = this.#to;
    if (this.#from.sameParent(this.#to)) {
      return this.#checked(new Transform(this.#doc).delete(this.#from.pos, this.#to.pos).doc);
    }
    return left.type !== right.type || sameAttributes(left, right) ? this.#joined() : this.#apart();
  }

  #joined(): Cut {
    const text = this.#textBefore().append(this.#textBehind());
    let left = this.#from.parent.copy(text);
    for (let depth = this.#from.depth - 1; depth > this.#depth; depth--) {
      const holder = this.#from.node(depth);
      const before = holder.children.slice(0, this.#from.index(depth));
      left = this.#kept(holder, holder.copy(Fragment.fromArray([...before, left])));
    }
    const rest = this.#behind(undefined, this.#depth + 1);
    if (this.#emptiesTypedBlock) return { is: "empties a typed block" };
    const holder = this.#depth === 0 ? undefined : this.#from.before(this.#depth);
    const next = withChildren(this.#doc, holder, (children) => [
      ...children.slice(0, this.#from.index(this.#depth)),
      left,
      ...(rest === undefined ? [] : [rest]),
      ...children.slice(this.#to.index(this.#depth) + 1),
    ]);
    if (holder !== undefined) {
      this.#kept(this.#from.node(this.#depth), next.nodeAt(holder) as ProseMirrorNode);
    }
    return this.#checked(next);
  }

  #apart(): Cut {
    const [before, behind] = [this.#textBefore(), this.#textBehind()];
    const left = before.size === 0 ? undefined : this.#from.parent.copy(before);
    const right = behind.size === 0 ? undefined : this.#to.parent.copy(behind);
    for (let depth = this.#depth; depth >= 0; depth--) {
      this.#shortened = new Set();
      const holder = this.#from.node(depth);
      const { name } = holder.type;
      if (!HOLDS_WHAT_REMAINS.has(name) && typedBlockOf(holder.type) === undefined) continue;
      const kept = [this.#before(left, depth), this.#behind(right, depth)];
      const children = kept.flatMap((side) => side?.children ?? []);
      if (depth === 0 && children.length === 0) {
        children.push(this.#doc.type.schema.nodes.paragraph.create());
      }
      const candidate = holder.copy(Fragment.fromArray(children));
      if (shapeRefusal(holder, candidate) !== undefined) continue;
      if (depth === 0) return this.#checked(candidate);
      const index = this.#from.index(depth - 1);
      const around = depth === 1 ? undefined : this.#from.before(depth - 1);
      return this.#checked(
        withChildren(this.#doc, around, (siblings) =>
          siblings.map((sibling, at) => (at === index ? candidate : sibling))
        )
      );
    }
    return {
      is: "misshapen",
      refusal: outsideSchema("replacement does not fit document"),
    };
  }

  #textBefore(): Fragment {
    return this.#from.parent.content.cut(0, this.#from.parentOffset);
  }

  #textBehind(): Fragment {
    return this.#to.parent.content.cut(this.#to.parentOffset);
  }

  #before(side: ProseMirrorNode | undefined, downTo: number): ProseMirrorNode | undefined {
    return this.#side(this.#from, side, downTo, (holder, index, inside) => [
      ...holder.children.slice(0, index),
      ...inside,
    ]);
  }

  #behind(side: ProseMirrorNode | undefined, downTo: number): ProseMirrorNode | undefined {
    return this.#side(this.#to, side, downTo, (holder, index, inside) => [
      ...inside,
      ...holder.children.slice(index + 1),
    ]);
  }

  #side(
    $at: ResolvedPos,
    innermost: ProseMirrorNode | undefined,
    downTo: number,
    childrenOf: (holder: ProseMirrorNode, index: number, inside: Nodes) => Nodes
  ): ProseMirrorNode | undefined {
    let side = innermost;
    for (let depth = $at.depth - 1; depth >= downTo; depth--) {
      const holder = $at.node(depth);
      const children = childrenOf(holder, $at.index(depth), side === undefined ? [] : [side]);
      side = this.#repaired(holder, children);
    }
    return side;
  }

  #repaired(holder: ProseMirrorNode, children: Nodes): ProseMirrorNode | undefined {
    const { name, schema } = holder.type;
    if (children.length === 0 && name !== "table_header_row") {
      this.#emptiesTypedBlock ||= typedBlockOf(holder.type) !== undefined;
      return undefined;
    }
    const lacking: ProseMirrorNode[] = [];
    if (name === "list_item" && children[0].type.name !== "paragraph") {
      lacking.push(schema.nodes.paragraph.create());
    }
    if (name === "table" && children[0].type.name !== "table_header_row") {
      lacking.push(this.#kept(holder.child(0), schema.nodes.table_header_row.create()));
    }
    return this.#kept(holder, holder.copy(Fragment.fromArray([...lacking, ...children])));
  }

  #kept(holder: ProseMirrorNode, kept: ProseMirrorNode): ProseMirrorNode {
    if (ROWS.has(holder.type.name) && kept.childCount < holder.childCount) {
      this.#shortened.add(kept);
    }
    return kept;
  }

  #checked(next: ProseMirrorNode): Cut {
    const refusal = shapeRefusal(this.#doc, next);
    return refusal === undefined
      ? { is: "cut", doc: next, shortened: this.#shortened }
      : { is: "misshapen", refusal };
  }
}

export function withoutText(doc: ProseMirrorNode, from: number, to: number): Cut {
  return new Cutting(doc, from, to).cut();
}
