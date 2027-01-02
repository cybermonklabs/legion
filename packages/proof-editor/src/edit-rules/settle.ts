import type { TextCounts } from "@legion/contracts/dispatch-editor-text";
import { Mark, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { BLOCK_ID_ATTR, blockIdOf, withBlockIds } from "../editor/schema/block-ids.js";
import { labelKey } from "../piece-reader.js";
import { aligned, writtenChildren } from "../read-back.js";
import type { Place, Writing } from "../server-text.js";
import type { Written } from "./messages.js";
import { Lacking, putOf, type Run } from "./run.js";
import type { PlacedNodes } from "./seats.js";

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

function eachBlock(node: ProseMirrorNode, visit: (block: ProseMirrorNode) => void): void {
  visit(node);
  if (!node.isTextblock) for (const child of node.children) eachBlock(child, visit);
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
    Object.keys(one.attrs).every(
      (name) =>
        name === BLOCK_ID_ATTR ||
        JSON.stringify(one.attrs[name]) === JSON.stringify(other.attrs[name])
    ) &&
    one.children.every((child, index) => sameButIds(child, other.child(index)))
  );
}

function isEmptyParagraph(node: ProseMirrorNode): boolean {
  return node.type.name === "paragraph" && node.childCount === 0;
}

function isList({ type: { name } }: ProseMirrorNode): boolean {
  return name === "bullet_list" || name === "ordered_list";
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

interface HeldBefore {
  readonly block: ProseMirrorNode;
  readonly node: ProseMirrorNode;
}

class Settling {
  readonly #run: Run;
  readonly #doc: ProseMirrorNode;
  readonly #footnotes: readonly string[];
  #held: ReadonlyMap<string, HeldBefore> | undefined;
  readonly #stale = new Map<ProseMirrorNode, ReadonlySet<string | null> | undefined>();

  constructor(run: Run) {
    this.#run = run;
    this.#doc = withBlockIds(run.doc, () => run.freshId());
    this.#footnotes = this.#footnotesNow();
  }

  written(): readonly Written[] {
    return this.#run.settledTo(this.#doc).map((placed) => this.#writtenAt(placed));
  }

  #footnotesNow(): readonly string[] {
    const labels = new Map(this.#run.request.footnotes.map((label) => [labelKey(label), label]));
    const each = (doc: ProseMirrorNode, visit: (label: string) => void) => {
      if (doc === this.#run.start && doc === this.#run.doc) return;
      for (const block of doc.children) {
        eachBlock(block, ({ type, attrs }) => {
          if (type.name === "footnote_definition") visit(attrs.label);
        });
      }
    };
    each(this.#run.start, (label) => labels.delete(labelKey(label)));
    each(this.#doc, (label) => labels.set(labelKey(label), label));
    return [...labels.values()];
  }

  #writtenAt(placed: PlacedNodes): Written {
    const { from, to } = placed.where;
    const replaced: ProseMirrorNode[] = [];
    for (let seat = from; seat < to; seat++) {
      if (!this.#run.givenWhole(seat)) throw new Lacking({ is: "blocks", at: [seat] });
      replaced.push(this.#run.givenAt(seat));
    }
    const at = placed.nodes.length === 0 ? 0 : this.#doc.children.indexOf(placed.nodes[0]);
    const place = this.#placeOf(placed, from);
    const write = (blocks: readonly ProseMirrorNode[]) =>
      this.#write(blocks, place, place === "inside" ? this.#listsBefore(at) : []);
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
      same: writing.same,
    };
  }

  #placeOf({ nodes }: PlacedNodes, from: number): Place {
    if (from > 0) return "inside";
    return nodes.length === this.#doc.childCount && this.#run.whole ? "whole" : "opening";
  }

  #listsBefore(at: number): readonly ProseMirrorNode[] {
    const { children } = this.#doc;
    let from = at;
    while (from > 0 && (isList(children[from - 1]) || isEmptyParagraph(children[from - 1]))) from--;
    while (from < at && !isList(children[from])) from++;
    return children.slice(from, at);
  }

  #write(
    blocks: readonly ProseMirrorNode[],
    place: Place,
    before: readonly ProseMirrorNode[]
  ): Writing {
    const footnotes = place === "whole" ? [] : this.#footnotes;
    const run = { blocks, place, footnotes, before, readBack: true };
    return this.#run.text.writeRuns([run])[0];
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
    const writing = this.#write([block], "inside", []);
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
