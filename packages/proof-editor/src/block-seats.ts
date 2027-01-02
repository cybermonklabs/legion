import { unsupportedDirectiveReason } from "./block-schema.js";
import { lineFeedText } from "./line-feeds.js";
import { ContainerLines, type LineRefusal, paragraphLineReader } from "./paragraph-lines.js";
import type { MdastNode } from "./typed-block-drawing.js";

export const HOLD_WORDS: Readonly<Record<string, true>> = {
  heading: true,
  paragraph: true,
  table: true,
};

export interface Seat {
  readonly node: MdastNode;
  readonly siblings: readonly MdastNode[];
  readonly index: number;
  readonly above?: Seat;
}

export function startOf(node: MdastNode): number {
  return node.position?.start?.offset ?? 0;
}

export function endOf(node: MdastNode): number {
  return node.position?.end?.offset ?? 0;
}

export function pathOf(seat: Seat): number[] {
  const path: number[] = [];
  for (let at: Seat | undefined = seat; at !== undefined; at = at.above) path.unshift(at.index);
  return path;
}

export function ancestorsOf(seat: Seat): MdastNode[] {
  const ancestors: MdastNode[] = [];
  for (let at = seat.above; at !== undefined; at = at.above) ancestors.unshift(at.node);
  return ancestors;
}

export function firstIn<Found>(
  blocks: readonly MdastNode[],
  look: (seat: Seat) => Found | undefined,
  above?: Seat
): Found | undefined {
  for (const [index, node] of blocks.entries()) {
    const seat = { node, siblings: blocks, index, above };
    const inside = HOLD_WORDS[node.type] ? [] : (node.children ?? []);
    const found = look(seat) ?? firstIn(inside, look, seat);
    if (found !== undefined) return found;
  }
  return undefined;
}

export function nextBlock(
  seat: Seat
): { readonly next: MdastNode; readonly after: Seat } | undefined {
  for (let after: Seat | undefined = seat; after !== undefined; after = after.above) {
    const next = after.siblings[after.index + 1];
    if (next !== undefined) return { next, after };
  }
  return undefined;
}

export class Lines {
  readonly text: string;
  readonly #containers: ContainerLines;
  readonly #refusalIn: ReturnType<typeof paragraphLineReader>;
  readonly endsInCr: (offset: number) => boolean;
  readonly #before: number;
  readonly #starts: number[] = [0];

  constructor(text: string, before: number, endsInCr: (offset: number) => boolean) {
    this.text = text;
    this.endsInCr = endsInCr;
    this.#before = before;
    this.#containers = new ContainerLines(text);
    this.#refusalIn = paragraphLineReader(lineFeedText(text), unsupportedDirectiveReason);
    for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
      this.#starts.push(at + 1);
    }
  }

  lineOf(offset: number): number {
    let low = 0;
    let high = this.#starts.length;
    while (high - low > 1) {
      const middle = (low + high) >>> 1;
      if (this.#starts[middle] <= offset) low = middle;
      else high = middle;
    }
    return low + 1;
  }

  numberOf(offset: number): number {
    return this.lineOf(offset) - this.#before;
  }

  startOf(line: number): number {
    return this.#starts[line - 1];
  }

  wordsOf(line: number, ancestors: readonly MdastNode[]): { offset: number; indent: number } {
    return this.#containers.contentOf(this.startOf(line), ancestors);
  }

  directiveLineIn(paragraph: Seat): LineRefusal | undefined {
    const { node, siblings, above } = paragraph;
    const ancestors = ancestorsOf(paragraph);
    const holdsACheckbox =
      typeof (above?.node as { checked?: boolean | null })?.checked === "boolean";
    return this.#refusalIn({
      start: startOf(node),
      end: endOf(node),
      ancestors,
      opensWithCheckbox:
        holdsACheckbox && siblings.find(({ type }) => type === "paragraph") === node,
      directives: ancestors.filter(({ type }) => type === "containerDirective").length,
    });
  }

  restOfLine(offset: number): string {
    const end = this.text.indexOf("\n", offset);
    return this.text.slice(offset, end === -1 ? undefined : end);
  }

  followsRightAfter(next: MdastNode, node: MdastNode): boolean {
    return this.lineOf(startOf(next)) === this.lineOf(endOf(node)) + 1;
  }
}
