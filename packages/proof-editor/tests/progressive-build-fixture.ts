import * as Y from "yjs";

export const BLOCKS = 160;

export function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

export function paragraphs(blocks: number): string {
  return `${Array.from({ length: blocks }, (_, index) => paragraph(index)).join("\n\n")}\n`;
}

export function blocksBuilt(root: HTMLElement): number {
  return root.querySelectorAll("[data-block-id]").length;
}

export function textOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) {
    const delta = node.toDelta() as { insert?: unknown }[];
    return delta.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
  }
  return node instanceof Y.XmlFragment ? node.toArray().map(textOf).join("") : "";
}

export function everyBlockText(fragment: Y.XmlFragment): string[] {
  return fragment.toArray().map(textOf);
}

export interface Batch {
  readonly after: number;
  readonly before: number;
  readonly ids: readonly string[];
}
