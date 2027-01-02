import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { labelKey } from "../piece-reader.js";
import type { Place, Writing } from "../server-text.js";
import type { Run } from "./run.js";

type Nodes = readonly ProseMirrorNode[];

export function eachBlock(node: ProseMirrorNode, visit: (block: ProseMirrorNode) => void): void {
  visit(node);
  if (!node.isTextblock) for (const child of node.children) eachBlock(child, visit);
}

function isEmptyParagraph(node: ProseMirrorNode): boolean {
  return node.type.name === "paragraph" && node.childCount === 0;
}

export function opensWithItsFrontmatter({ children }: ProseMirrorNode): boolean {
  const written = children.filter((child) => !isEmptyParagraph(child));
  return written.slice(1).every(({ type }) => type.name !== "frontmatter");
}

function isList({ type: { name } }: ProseMirrorNode): boolean {
  return name === "bullet_list" || name === "ordered_list";
}

export function footnotesOf(run: Run, doc: ProseMirrorNode): readonly string[] {
  const { start, request } = run;
  if (doc === start) return request.footnotes;
  const labels = new Map(request.footnotes.map((label) => [labelKey(label), label]));
  const each = (of: ProseMirrorNode, visit: (label: string) => void) =>
    eachBlock(of, ({ type, attrs }) => {
      if (type.name === "footnote_definition") visit(attrs.label);
    });
  each(start, (label) => labels.delete(labelKey(label)));
  each(doc, (label) => labels.set(labelKey(label), label));
  return [...labels.values()];
}

export class DocumentWriter {
  readonly #run: Run;
  readonly #doc: ProseMirrorNode;
  readonly #footnotes: readonly string[];

  constructor(run: Run, doc: ProseMirrorNode) {
    this.#run = run;
    this.#doc = doc;
    this.#footnotes = footnotesOf(run, doc);
  }

  inPlaceOf(nodes: Nodes, from: number): (blocks: Nodes) => Writing {
    const place = this.#placeOf(nodes, from);
    const at = nodes.length === 0 ? 0 : this.#doc.children.indexOf(nodes[0]);
    const before = place === "inside" ? this.#listsBefore(at) : [];
    return (blocks) => this.#write(blocks, place, before);
  }

  alone(block: ProseMirrorNode): Writing {
    const place = block.type.name === "frontmatter" ? "opening" : "inside";
    return this.#write([block], place, []);
  }

  #placeOf(nodes: Nodes, from: number): Place {
    if (from > 0) return "inside";
    return nodes.length === this.#doc.childCount && this.#run.whole ? "whole" : "opening";
  }

  #listsBefore(at: number): Nodes {
    const { children } = this.#doc;
    let from = at;
    while (from > 0 && (isList(children[from - 1]) || isEmptyParagraph(children[from - 1]))) from--;
    while (from < at && !isList(children[from])) from++;
    return children.slice(from, at);
  }

  #write(blocks: Nodes, place: Place, before: Nodes): Writing {
    const footnotes = place === "whole" ? [] : this.#footnotes;
    const run = { blocks, place, footnotes, before, readBack: true };
    return this.#run.text.writeRuns([run])[0];
  }
}
