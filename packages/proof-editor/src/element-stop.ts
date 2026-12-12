/**
 * The early element count of a strict read that weighs its elements against a write's budget
 * (./element-budget.ts), and the place of that weight among the read's refusals.
 *
 * The parse counts, while micromark tokenizes, each container micromark opens (a list item, a
 * quote, a footnote definition, a typed block), each body row of a table with the cells its
 * dividers hold, and each hard break, through the hook `elementCount` that the parser patches call
 * (docs/upstream.md). Each weighs what its node weighs at least on the syntax tree, and no later
 * step of the parse removes that node, so the count is a lower bound of the tree's weight. Where it
 * passes what the budget has left, the parse stops (`EarlyElementStop`) before micromark makes the
 * tokens of the rest. A paragraph and a heading are not counted: micromark tries them inside the
 * checks of whether a line interrupts a block, whose tokens it throws away.
 *
 * The document service weighs a write's tree before it holds the tree to its schema, so the
 * schema's refusals wait for the weight (`afterElementWeight`): a weighed read keeps the first one,
 * reads on to the tree the remark steps leave, which the engine host weighs, and gives that refusal
 * only where the tree stays within the budget. A nesting refusal, which the service gives while it
 * parses, does not wait.
 *
 * A call of the engine host is synchronous, so one read is weighed at a time; the read of a stopped
 * read's first lines (./engine-host.ts) weighs inside it and leaves it as it found it.
 */
import { BLOCK, type ElementBudget, HARD_BREAK, TABLE_CELL } from "./element-budget.js";

/** The stop of a parse whose early count passed the budget, at the UTF-16 offset of the construct
 *  whose weight passed it. */
export class EarlyElementStop extends Error {
  constructor(readonly at: number) {
    super("the elements read so far pass the element budget");
  }
}

/** What a construct `elementCount` names weighs at least, or 0 for one it does not count. */
function leastWeight(kind: string, cells: number): number {
  switch (kind) {
    case "list":
    case "blockQuote":
    case "gfmFootnoteDefinition":
    case "directiveContainer":
      return BLOCK;
    case "tableRow":
      return BLOCK + TABLE_CELL * cells;
    case "hardBreakEscape":
    case "hardBreakTrailing":
      return HARD_BREAK;
  }
  return 0;
}

interface WeighedRead {
  /** Counts a construct the parse made, at the UTF-16 offset where it stands; undefined where the
   *  read counts nothing while it parses. */
  readonly count: ((kind: string, at: number, cells: number) => void) | undefined;
  /** The first schema refusal the read keeps for after the weight. */
  refusal: Error | undefined;
}

let weighed: WeighedRead | undefined;

/**
 * Runs `read`, a strict read that weighs its elements against `budget`, as a weighed read: its
 * schema refusals wait for the weight, and where `early` is set its parse counts what it makes as
 * it goes, past `from`, the UTF-16 offset where the caller's markdown starts after what the server
 * wrote ahead of it, which weighs nothing.
 */
export function weighing<T>(budget: ElementBudget, from: number, early: boolean, read: () => T): T {
  const outer = weighed;
  let made = 0;
  const reached = new Map<string, number>();
  const count = (kind: string, at: number, cells: number): void => {
    const weight = leastWeight(kind, cells);
    // A construct tried inside a check and again for real reaches the hook twice at one place.
    if (weight === 0 || at < from || at <= (reached.get(kind) ?? -1)) return;
    reached.set(kind, at);
    made += weight;
    if (made > budget.remaining) throw new EarlyElementStop(at);
  };
  weighed = { count: early ? count : undefined, refusal: undefined };
  try {
    return read();
  } finally {
    weighed = outer;
  }
}

/** The micromark extension of a strict parse's hook `elementCount`, which counts for the weighed
 *  read under way and does nothing outside one. */
export const elementCountExtension = {
  elementCount: {
    null: [(kind: string, at: number, cells: number) => weighed?.count?.(kind, at, cells)],
  },
};

/** Runs `check`, schema checks of a strict read's tree; under a weighed read, its refusal waits for
 *  the weight, and once one waits no later check runs, since the read gives no later refusal. A
 *  throw that is no refusal, a built-in error, is a defect and is thrown at once. */
export function afterElementWeight(check: () => void): void {
  const read = weighed;
  if (read?.refusal !== undefined) return;
  try {
    check();
  } catch (error) {
    if (
      read === undefined ||
      !(error instanceof Error) ||
      Object.getPrototypeOf(error) !== Error.prototype
    ) {
      throw error;
    }
    read.refusal = error;
  }
}

/** The refusal the weighed read under way keeps for after its weight, if any. */
export function waitingRefusal(): Error | undefined {
  return weighed?.refusal;
}
