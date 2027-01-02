import type { TextCounts } from "@legion/contracts/dispatch-editor-text";
import { Fragment, Mark, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf, isIdentifiedBlock, withBlockIds } from "../editor/schema/block-ids.js";
import { aligned, writtenChildren } from "../read-back.js";
import type { Writing } from "../server-text.js";
import { sameAttributes, withId } from "./copies.js";
import type { Written } from "./messages.js";
import { Lacking, putOf, type Run } from "./run.js";
import type { PlacedNodes } from "./seats.js";
import { DocumentWriter, eachBlock, opensWithItsFrontmatter } from "./writing.js";

const DERIVED: Readonly<Record<string, string>> = {
  bullet_list: "spread",
  list_item: "spread",
  ordered_list: "spread",
  table_cell: "alignment",
  table_header: "alignment",
};

const ASIDE: ReadonlySet<string> = new Set(Object.values(DERIVED));

const ALIGNMENTS: ReadonlySet<unknown> = new Set(["left", "center", "right"]);

type Visit = (node: ProseMirrorNode, read: ProseMirrorNode, name: string) => void;

function derivedValue(node: ProseMirrorNode, name: string): unknown {
  const value = node.attrs[name];
  return name === "alignment" && !ALIGNMENTS.has(value) ? null : value;
}

function eachDerivedDifference(node: ProseMirrorNode, back: ProseMirrorNode, visit: Visit): void {
  if (node.type !== back.type || node.isTextblock) return;
  const name = DERIVED[node.type.name];
  if (name !== undefined && derivedValue(node, name) !== derivedValue(back, name)) {
    visit(node, back, name);
  }
  const written = writtenChildren(node);
  for (const [at, backAt] of aligned(node, written, back.children, ASIDE).pairs) {
    eachDerivedDifference(written[at], back.child(backAt), visit);
  }
}

function holdsDerived(block: ProseMirrorNode): boolean {
  let holds = false;
  eachBlock(block, ({ type: { name } }) => {
    holds ||= name === "table" || name === "bullet_list" || name === "ordered_list";
  });
  return holds;
}

function sameButIds(one: ProseMirrorNode, other: ProseMirrorNode): boolean {
  if (one === other) return true;
  return (
    one.type === other.type &&
    one.text === other.text &&
    Mark.sameSet(one.marks, other.marks) &&
    one.childCount === other.childCount &&
    sameAttributes(one, other) &&
    one.children.every((child, index) => sameButIds(child, other.child(index)))
  );
}

function isEmptiedTask(node: ProseMirrorNode): boolean {
  if (node.type.name !== "list_item" || typeof node.attrs.checked !== "boolean") return false;
  const first = node.child(0);
  return (
    node.childCount > 1 &&
    first.type.name === "paragraph" &&
    first.children.every(({ type, attrs }) => type.name === "hardbreak" && !attrs.isInline)
  );
}

function withMissingIds(run: Run, node: ProseMirrorNode): ProseMirrorNode {
  const lacks = isIdentifiedBlock(node) && blockIdOf(node) === null;
  const named = lacks ? withId(node, run.freshId()) : node;
  if (named.isLeaf || named.isTextblock) return named;
  const children = named.children.map((child) => withMissingIds(run, child));
  return children.every((child, index) => child === named.child(index))
    ? named
    : named.copy(Fragment.fromArray(children));
}

function withIds(run: Run): ProseMirrorNode {
  const { doc } = run;
  if (!run.request.changes.some((change) => "at" in change)) {
    return withBlockIds(doc, () => run.freshId());
  }
  const stood = new Set(run.start.children);
  const named = (block: ProseMirrorNode) => (stood.has(block) ? block : withMissingIds(run, block));
  return doc.copy(Fragment.fromArray(doc.children.map(named)));
}

interface HeldBefore {
  readonly block: ProseMirrorNode;
  readonly node: ProseMirrorNode;
}

class Settling {
  readonly #run: Run;
  readonly #doc: ProseMirrorNode;
  readonly #writer: DocumentWriter;
  #held: ReadonlyMap<string, HeldBefore> | undefined;
  readonly #stale = new Map<ProseMirrorNode, ReadonlySet<string | null> | undefined>();

  constructor(run: Run) {
    this.#run = run;
    this.#doc = withIds(run);
    this.#writer = new DocumentWriter(run, this.#doc);
  }

  written(): readonly Written[] {
    return this.#run.settledTo(this.#doc).map((placed) => this.#writtenAt(placed));
  }

  #writtenAt(placed: PlacedNodes): Written {
    const { from, to } = placed.where;
    const replaced: ProseMirrorNode[] = [];
    for (let seat = from; seat < to; seat++) {
      if (!this.#run.givenWhole(seat)) throw new Lacking({ is: "blocks", at: [seat] });
      replaced.push(this.#run.givenAt(seat));
    }
    const write = this.#writer.inPlaceOf(placed.nodes, from);
    let nodes = placed.nodes;
    let writing = write(nodes);
    const settled = this.#withDerived(nodes, writing, write);
    if (settled.some((node, index) => node !== nodes[index])) {
      nodes = settled;
      writing = write(nodes);
    }
    if (writing.kind === "refused")
      throw new Error(`the edit cannot be written: ${writing.reason}`);
    const counts = "counts" in writing ? writing.counts : undefined;
    return {
      put: putOf({ where: placed.where, nodes }),
      markdown: writing.markdown,
      starts: writing.starts,
      offsets: writing.offsets,
      grew: this.#grewBy(counts, replaced, from),
      same: writing.same && opensWithItsFrontmatter(this.#doc),
    };
  }

  #grewBy(
    counts: TextCounts | undefined,
    replaced: readonly ProseMirrorNode[],
    from: number
  ): TextCounts {
    const grew = { elements: 0, nodes: 0, cells: 0, ...counts };
    if (counts === undefined) return grew;
    for (const [index, block] of replaced.entries()) {
      const held = this.#run.markdown.get(block);
      if (held === undefined) throw new Lacking({ is: "blocks", at: [from + index] });
      const was = this.#run.text.countsOf(held, from + index === 0 ? "opening" : "inside");
      grew.elements -= was.elements;
      grew.nodes -= was.nodes;
      grew.cells -= was.cells;
    }
    return grew;
  }

  #withDerived(
    nodes: readonly ProseMirrorNode[],
    writing: Writing,
    write: (blocks: readonly ProseMirrorNode[]) => Writing
  ): readonly ProseMirrorNode[] {
    const readOf = (from: Writing) => ("read" in from ? from.read : undefined);
    const together = readOf(writing);
    return nodes.map((node, index) => {
      if (!holdsDerived(node)) return node;
      const id = blockIdOf(node);
      const previous = this.#run.start.children.filter((block) => blockIdOf(block) === id).at(-1);
      if (previous !== undefined && sameButIds(previous, node)) return node;
      const back = together?.length === nodes.length ? together[index] : readOf(write([node]))?.[0];
      return this.#settled(node, back);
    });
  }

  #settled(block: ProseMirrorNode, back: ProseMirrorNode | undefined): ProseMirrorNode {
    const attributes = new Map<ProseMirrorNode, Record<string, unknown>>();
    const set = (node: ProseMirrorNode, name: string, value: unknown) =>
      attributes.set(node, { ...attributes.get(node), [name]: value });
    if (back !== undefined) {
      eachDerivedDifference(block, back, (node, read, name) => {
        if (!this.#keeps(node)) set(node, name, read.attrs[name]);
      });
    }
    eachBlock(block, (node) => {
      if (isEmptiedTask(node) && this.#unchanged(node) === undefined) set(node, "checked", null);
    });
    if (attributes.size === 0) return block;
    const rebuilt = (node: ProseMirrorNode): ProseMirrorNode => {
      const own = attributes.get(node);
      if (node.isTextblock || node.isLeaf) return node;
      const children = node.children.map(rebuilt);
      if (own === undefined && children.every((child, index) => child === node.child(index))) {
        return node;
      }
      return node.type.create({ ...node.attrs, ...own }, children, node.marks);
    };
    return rebuilt(block);
  }

  #unchanged(node: ProseMirrorNode): HeldBefore | undefined {
    if (this.#held === undefined) {
      const held = new Map<string, HeldBefore>();
      for (const block of this.#run.start.children) {
        eachBlock(block, (node) => {
          const id = blockIdOf(node);
          if (id !== null && DERIVED[node.type.name] !== undefined) held.set(id, { block, node });
        });
      }
      this.#held = held;
    }
    const previous = this.#held.get(blockIdOf(node) ?? "");
    return previous !== undefined && sameButIds(previous.node, node) ? previous : undefined;
  }

  #keeps(node: ProseMirrorNode): boolean {
    const held = this.#unchanged(node);
    if (held === undefined) return false;
    const { block } = held;
    if (!this.#stale.has(block)) this.#stale.set(block, this.#staleIn(block));
    const stale = this.#stale.get(block);
    return stale === undefined || stale.has(blockIdOf(node));
  }

  #staleIn(block: ProseMirrorNode): ReadonlySet<string | null> | undefined {
    const writing = this.#writer.alone(block);
    const [back] = ("read" in writing && writing.read) || [];
    if (back === undefined) return undefined;
    const stale = new Set<string | null>();
    eachDerivedDifference(block, back, (node) => stale.add(blockIdOf(node)));
    return stale;
  }
}

export function settle(run: Run): readonly Written[] {
  return new Settling(run).written();
}
