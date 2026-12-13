/** The strict read folds committed block/line facts before native inline tokens. Keeping counts
 *  instead of events lets a stopped read name its guard without constructing another tree. */
import type { Event, ParseContext, TokenizeContext } from "micromark-util-types";
import { blockNestingRefusal } from "./block-nesting.js";
import type { ElementBudget } from "./element-budget.js";

export class EarlyElementStop extends Error {
  /** `linesPast` line breaks past `at` start the line that stopped: a table keeps only where its
   *  head starts until it ends, when its rows are charged. */
  constructor(
    readonly at: number,
    readonly phase: "block" | "inline",
    readonly blockRefusalAt: number | undefined,
    readonly needsNestingRead: boolean,
    readonly linesPast = 0
  ) {
    super("the parser's native count passed the element guard");
  }
}

type GuardContext = TokenizeContext & { _elementGuardFrom?: number };
interface InlineCount {
  pending: number;
  nested: number;
  previousDataEnd: number;
  lastAt: number;
}

interface OpenTable {
  readonly at: number;
  readonly width: number;
  readonly header: boolean;
  rows: number;
  rowLine: boolean;
}

type CountBlock = (kind: string, at: number, units: number, parser?: ParseContext) => void;
type CountInline = (
  events: readonly Event[],
  context: GuardContext,
  labelResolved?: boolean
) => void;

interface WeighedRead {
  readonly count: CountBlock | undefined;
  readonly inline: CountInline | undefined;
  readonly matched: ((units: number, context: GuardContext) => void) | undefined;
  refusal: Error | undefined;
}

let weighed: WeighedRead | undefined;

/** Runs `read` under `budget`, answering its result and the nodes its parse counted, which the
 *  write adds to the nodes its later reads start from. */
export function weighing<T>(
  budget: ElementBudget,
  from: number,
  early: boolean,
  read: () => T
): { readonly result: T; readonly nodes: number } {
  const outer = weighed;
  let blocks = 0;
  let inlines = 0;
  let directives = 0;
  let inlineNestingPossible = false;
  let parser: ParseContext | undefined;
  const reached = new Map<string, number>();
  const inlineCounts = new WeakMap<GuardContext, InlineCount>();
  let table: OpenTable | undefined;
  // Goldmark's guard held every node a write's parses made against twice its limit, so a read
  // late in a write starts from the nodes the write's earlier reads made, not from what its
  // weight has left.
  const guard = 2 * budget.limit - budget.nodes;
  const stop = (at: number, phase: "block" | "inline", linesPast = 0): never => {
    throw new EarlyElementStop(
      at,
      phase,
      parser === undefined ? undefined : blockNestingRefusal(parser),
      directives > 0 || (phase === "inline" && inlineNestingPossible),
      linesPast
    );
  };
  const charge = (phase: "block" | "inline", at: number, units: number): void => {
    if (at < from || units === 0) return;
    if (phase === "block") blocks += units;
    else inlines += units;
    if (blocks + inlines > guard) stop(at, phase);
  };
  // Goldmark's table transformer charges every row, the head's included, at the delimiter row's
  // width when the table's paragraph closes, after each of its lines was charged.
  const closeTable = (): void => {
    if (table === undefined) return;
    const { at, width, header, rows } = table;
    table = undefined;
    const charged = rows + (header ? 1 : 0);
    const passing = Math.floor((guard - blocks - inlines) / width);
    if (passing < charged) {
      const row = header ? passing : passing + 1;
      stop(at, "block", row === 0 ? 0 : row + 1);
    }
    blocks += charged * width;
  };
  const count: CountBlock = (kind, at, units, context) => {
    if (context !== undefined) parser = context;
    if (at <= (reached.get(kind) ?? -1)) return;
    reached.set(kind, at);
    switch (kind) {
      case "list":
        charge("block", at, units || 1);
        break;
      case "directiveContainer":
        directives++;
        charge("block", at, 1);
        break;
      case "blockLine":
        charge("block", at, units);
        if (table === undefined) break;
        if (table.rowLine) table.rowLine = false;
        else closeTable();
        break;
      case "blockQuote":
      case "gfmFootnoteDefinition":
        charge("block", at, 1);
        break;
      case "tableHead":
        table = { at, width: units, header: at >= from, rows: 0, rowLine: true };
        break;
      case "tableRow":
        if (table === undefined) break;
        if (at >= from) table.rows++;
        table.rowLine = true;
        break;
      case "flowEnd":
        closeTable();
        break;
    }
  };
  const inline: CountInline = (events, context, labelResolved = false) => {
    parser = context.parser;
    let state = inlineCounts.get(context);
    if (state === undefined) {
      state = { pending: 0, nested: 0, previousDataEnd: -1, lastAt: from };
      inlineCounts.set(context, state);
    }
    let { pending, nested, previousDataEnd } = state;
    for (let index = context._elementGuardFrom ?? 0; index < events.length; index++) {
      const event = events[index];
      if (event === undefined) continue;
      const [kind, token] = event;
      const atom =
        token.type === "codeText" ||
        token.type === "autolink" ||
        token.type === "htmlText" ||
        token.type === "link" ||
        token.type === "image";
      if (kind === "exit") {
        if (atom) nested--;
        continue;
      }
      if (
        (token.type === "attentionSequence" && token._open) ||
        token.type === "labelLink" ||
        token.type === "labelImage" ||
        atom
      ) {
        inlineNestingPossible = true;
      }
      if (nested > 0) {
        if (atom) nested++;
        continue;
      }
      const at = token.start.offset;
      state.lastAt = at;
      if (token.type === "lineEnding" || token.type === "hardBreakTrailing") {
        if (index + 2 < events.length) {
          state.lastAt = token.end.offset;
          charge("inline", token.end.offset, pending);
        }
        pending = 0;
        previousDataEnd = -1;
      } else if (
        token.type === "data" ||
        token.type === "characterEscape" ||
        token.type === "characterReference" ||
        token.type === "hardBreakEscape" ||
        (token.type === "attentionSequence" && !token._open && !token._close)
      ) {
        if (previousDataEnd !== at && pending > 0) charge("inline", at, pending);
        pending = 1;
        previousDataEnd = token.end.offset;
      } else if (
        token.type === "attentionSequence" ||
        token.type === "strikethroughSequenceTemporary" ||
        token.type === "labelLink" ||
        token.type === "labelImage" ||
        token.type === "labelEnd"
      ) {
        charge("inline", at, pending);
        pending = 1;
        previousDataEnd = -1;
      } else if (atom) {
        charge("inline", at, pending);
        pending = 1;
        previousDataEnd = -1;
        nested++;
      }
    }
    state.pending = labelResolved ? 0 : pending;
    state.nested = nested;
    state.previousDataEnd = labelResolved ? -1 : previousDataEnd;
  };
  const matched = (units: number, context: GuardContext): void => {
    const state = inlineCounts.get(context);
    if (state !== undefined) charge("inline", state.lastAt, units);
  };
  weighed = {
    count: early ? count : undefined,
    inline: early ? inline : undefined,
    matched: early ? matched : undefined,
    refusal: undefined,
  };
  try {
    return { result: read(), nodes: blocks + inlines };
  } finally {
    weighed = outer;
  }
}

export const elementCountExtension = {
  elementCount: {
    null: [
      (kind: string, at: number, units: number, parser?: ParseContext) =>
        weighed?.count?.(kind, at, units, parser),
    ],
  },
  elementGuard: {
    null: [
      (events: readonly Event[], context: GuardContext, labelResolved?: boolean) =>
        weighed?.inline?.(events, context, labelResolved),
    ],
  },
  elementGuardMatch: {
    null: [(units: number, context: GuardContext) => weighed?.matched?.(units, context)],
  },
};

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

export function waitingRefusal(): Error | undefined {
  return weighed?.refusal;
}
