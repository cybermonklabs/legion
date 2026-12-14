/** The strict read folds committed block/line facts before native inline tokens. Keeping counts
 *  instead of events lets a stopped read name its guard without constructing another tree. */
import type { Event, ParseContext, TokenizeContext } from "micromark-util-types";
import { blockNestingRefusal } from "./block-nesting.js";
import type { ElementBudget } from "./element-budget.js";

const INLINE_NESTING_BOUND = 100;

export class EarlyElementStop extends Error {
  /** `linesPast` line breaks past `at` start the line that stopped: a table keeps only where its
   *  head starts until it ends, when its rows are charged. A typed block or possibly over-deep
   *  inline syntax needs a nesting read; an attention match requires its closing run too. */
  constructor(
    readonly at: number,
    readonly phase: "block" | "inline",
    readonly blockRefusalAt: number | undefined,
    readonly typedBlocks: boolean,
    readonly inlineNesting: boolean,
    readonly reReadWhole = false,
    readonly linesPast = 0
  ) {
    super("the parser's native count passed the element guard");
  }
}

type GuardContext = TokenizeContext & { _elementGuardFrom?: number };
/** The kinds of run a closer can close: a closing run matches only an open run of its own kind. */
type RunKind = "*" | "_" | "~" | "~~";
const RUN_KINDS = ["*", "_", "~", "~~"] as const;
interface InlineCount {
  pending: number;
  nested: number;
  previousDataEnd: number;
  lastAt: number;
  openMarks: number;
  openLabels: number;
  pureMarker: string;
  /** The runs of each kind opened in the textblock, never lowered: a closer of a kind with none
   *  open closes nothing, so it nests nothing. */
  openRuns: Record<RunKind, number>;
  /** What of each kind can open and can close, never lowered: characters of an attention run,
   *  one for a run of tildes. A mark takes some of an opening run and some of a closing run of
   *  its own kind, so a kind makes no more marks than the lesser of the two. */
  opening: Record<RunKind, number>;
  closing: Record<RunKind, number>;
  /** The label openers read, each at most one link or image. */
  labels: number;
  /** The last run read, which the text read again past a stop can end with: there the end of the
   *  text follows it, which can let it close where the character after it did not. */
  lastRunKind: RunKind | undefined;
  lastRunSize: number;
}

/** The most marks, links and images that nest in the textblock `count` holds, whatever closes
 *  what: each needs an opener and a closer of its own kind. */
function marksPossible(count: InlineCount): number {
  let marks = count.labels;
  for (const kind of RUN_KINDS) {
    const boundary = count.lastRunKind === kind ? count.lastRunSize : 0;
    marks += Math.min(count.opening[kind], count.closing[kind] + boundary);
  }
  return marks;
}

interface OpenTable {
  readonly at: number;
  readonly width: number;
  readonly header: boolean;
  rows: number;
  rowLine: boolean;
  bodyRows: number;
  written: number;
}

/** The padding refusal of a read: how many tables it has read up to the last one past the
 *  write's padding, the cells all of them would add, and that last table's written and padded
 *  cells, which pmdoc's `WriteBudget.add` names. */
export interface PaddingRefusal {
  readonly tables: number;
  readonly cells: number;
  readonly written: number;
  readonly implied: number;
}

type CountBlock = (kind: string, at: number, units: number, parser?: ParseContext) => void;
type CountInline = (
  events: readonly Event[],
  context: GuardContext,
  labelResolved?: boolean,
  streaming?: boolean
) => void;

interface WeighedRead {
  readonly count: CountBlock | undefined;
  readonly inline: CountInline | undefined;
  readonly matched: ((units: number, context: GuardContext) => void) | undefined;
  refusal: Error | undefined;
  readonly padding: () => PaddingRefusal | undefined;
}

let weighed: WeighedRead | undefined;

/** Runs `read` under `budget`, answering its result, the nodes its parse counted, which the write
 *  adds to the nodes its later reads start from, and the stop the read went on past, if any. */
export function weighing<T>(
  budget: ElementBudget,
  from: number,
  early: boolean,
  read: () => T
): {
  readonly result: T;
  readonly nodes: number;
  readonly stopped: EarlyElementStop | undefined;
} {
  const outer = weighed;
  let blocks = 0;
  let inlines = 0;
  let directives = 0;
  let inlineNestingPossible = false;
  // The most marks, links and images any textblock read so far can nest (`marksPossible`); a code
  // span or an address inside them adds one. Both it and `inlineNestingPossible` must allow nesting
  // past the bound before a stop reads its text again: the second counts every opened run toward
  // the depth, even one that no closer of its kind follows, as the runs of two tildes in
  // `~a [~~a …a~ …` are.
  let marksBound = 0;
  let parser: ParseContext | undefined;
  const reached = new Map<string, number>();
  const inlineCounts = new WeakMap<GuardContext, InlineCount>();
  let table: OpenTable | undefined;
  let tables = 0;
  let padding = 0;
  let refused: PaddingRefusal | undefined;
  // The guard bounds the parse work of the whole write: the nodes all its parses make stay within
  // twice its limit, so a read late in a write starts from the nodes its earlier reads made, not
  // from what its weight has left.
  const guard = 2 * budget.limit - budget.nodes;
  // A stop at an attention match whose nesting may pass the bound can find that refusal only with
  // the closing runs, which may stand anywhere after it, so its nesting read is the whole Markdown
  // with no budget. The read goes on past such a stop, counting nothing more, and so is that
  // nesting read itself: the engine host answers the stop from it rather than reading again.
  let stopped: EarlyElementStop | undefined;
  const stop = (
    at: number,
    phase: "block" | "inline",
    linesPast = 0,
    reReadWhole = false
  ): void => {
    if (stopped !== undefined) return;
    const early = new EarlyElementStop(
      at,
      phase,
      parser === undefined ? undefined : blockNestingRefusal(parser),
      directives > 0,
      phase === "inline" && inlineNestingPossible && marksBound + 1 > INLINE_NESTING_BOUND,
      reReadWhole,
      linesPast
    );
    if (
      reReadWhole &&
      early.inlineNesting &&
      !early.typedBlocks &&
      early.blockRefusalAt === undefined
    ) {
      stopped = early;
      return;
    }
    throw early;
  };
  const charge = (
    phase: "block" | "inline",
    at: number,
    units: number,
    reReadWhole = false
  ): void => {
    if (stopped !== undefined || at < from || units === 0) return;
    if (phase === "block") blocks += units;
    else inlines += units;
    if (blocks + inlines > guard) stop(at, phase, 0, reReadWhole);
  };
  // A table counts every row, the head's included, at the delimiter row's width once it ends,
  // after each of its lines was charged, since the service pads each short row to that width. A
  // table whose padding takes the write past the cells its tables may add counts no more, nor
  // does any table after it: the read refuses that padding once the tree is weighed, before one
  // of those cells is made, unless the guard stops the parse first.
  const closeTable = (): void => {
    if (table === undefined) return;
    const { at, width, header, rows, bodyRows, written } = table;
    table = undefined;
    tables++;
    const implied = (bodyRows + 1) * width;
    padding += implied - written;
    if (padding > budget.padding) {
      refused = { tables, cells: padding, written, implied };
      return;
    }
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
        table = {
          at,
          width: units,
          header: at >= from,
          rows: 0,
          rowLine: true,
          bodyRows: 0,
          written: units,
        };
        break;
      case "tableRow":
        if (table === undefined) break;
        if (at >= from) table.rows++;
        table.bodyRows++;
        table.written += Math.min(units, table.width);
        table.rowLine = true;
        break;
      case "flowEnd":
        closeTable();
        break;
    }
  };
  const inline: CountInline = (events, context, labelResolved = false, streaming = false) => {
    parser = context.parser;
    let state = inlineCounts.get(context);
    if (state === undefined) {
      state = {
        pending: 0,
        nested: 0,
        previousDataEnd: -1,
        lastAt: from,
        openMarks: 0,
        openLabels: 0,
        pureMarker: "",
        openRuns: { "*": 0, _: 0, "~": 0, "~~": 0 },
        opening: { "*": 0, _: 0, "~": 0, "~~": 0 },
        closing: { "*": 0, _: 0, "~": 0, "~~": 0 },
        labels: 0,
        lastRunKind: undefined,
        lastRunSize: 0,
      };
      inlineCounts.set(context, state);
    }
    let { pending, nested, previousDataEnd, openMarks, openLabels, pureMarker } = state;
    const { openRuns, opening, closing } = state;
    // A trailing line ending at a streaming cut needs later events to know whether it is last.
    let end = events.length;
    if (streaming && end >= 2 && events[end - 1]?.[1].type === "lineEnding") end -= 2;
    for (let index = context._elementGuardFrom ?? 0; index < end; index++) {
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
      if (nested > 0) {
        if (atom) nested++;
        continue;
      }
      // Single-character runs of one marker with no open label match their nearest opener
      // immediately. Other runs add their full length until the textblock ends, an upper bound
      // that cannot miss an inline nesting refusal before the stop.
      if (token.type === "codeText") {
        if (openMarks + openLabels + 1 > INLINE_NESTING_BOUND) inlineNestingPossible = true;
      } else if (token.type === "labelLink" || token.type === "labelImage") {
        openLabels += 1;
        pureMarker = "";
        state.labels += 1;
        marksBound = Math.max(marksBound, marksPossible(state));
      } else if (token.type === "labelEnd") {
        if (labelResolved && openLabels + openMarks > INLINE_NESTING_BOUND) {
          inlineNestingPossible = true;
        }
      } else if (token.type === "attentionSequence" && (token._open || token._close)) {
        const length = token.end.offset - token.start.offset;
        const marker = context.sliceSerialize(token)[0] as "*" | "_";
        const closesARun = token._close === true && openRuns[marker] > 0;
        if (token._open) opening[marker] += length;
        if (token._close) closing[marker] += length;
        state.lastRunKind = marker;
        state.lastRunSize = length;
        marksBound = Math.max(marksBound, marksPossible(state));
        if (length === 1 && openLabels === 0) {
          if (token._close && openMarks > 0 && pureMarker === marker) {
            if (openMarks > INLINE_NESTING_BOUND) inlineNestingPossible = true;
            openMarks -= 1;
            if (openMarks === 0) pureMarker = "";
          } else if (token._open) {
            if (closesARun && openMarks > INLINE_NESTING_BOUND) inlineNestingPossible = true;
            pureMarker = openMarks === 0 || pureMarker === marker ? marker : "";
            openMarks += 1;
            openRuns[marker] += 1;
          } else if (closesARun && openMarks > INLINE_NESTING_BOUND) {
            inlineNestingPossible = true;
          }
        } else {
          pureMarker = "";
          if (closesARun && openMarks + openLabels > INLINE_NESTING_BOUND) {
            inlineNestingPossible = true;
          }
          if (token._open) {
            openMarks += length;
            openRuns[marker] += 1;
          }
        }
      } else if (token.type === "strikethroughSequenceTemporary") {
        const run = token.end.offset - token.start.offset === 1 ? "~" : "~~";
        pureMarker = "";
        if (token._open) opening[run] += 1;
        if (token._close) closing[run] += 1;
        state.lastRunKind = run;
        state.lastRunSize = 1;
        marksBound = Math.max(marksBound, marksPossible(state));
        if (token._close && openRuns[run] > 0 && openMarks + openLabels > INLINE_NESTING_BOUND) {
          inlineNestingPossible = true;
        }
        if (token._open) {
          openMarks += 1;
          openRuns[run] += 1;
        }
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
    if (labelResolved) {
      if (openLabels + openMarks > INLINE_NESTING_BOUND) inlineNestingPossible = true;
      if (openLabels > 0) openLabels -= 1;
    } else {
      context._elementGuardFrom = end;
    }
    state.pending = labelResolved ? 0 : pending;
    state.nested = nested;
    state.previousDataEnd = labelResolved ? -1 : previousDataEnd;
    state.openMarks = openMarks;
    state.openLabels = openLabels;
    state.pureMarker = pureMarker;
  };
  const matched = (units: number, context: GuardContext): void => {
    if (units > INLINE_NESTING_BOUND) inlineNestingPossible = true;
    const state = inlineCounts.get(context);
    if (state !== undefined) charge("inline", state.lastAt, units, true);
  };
  weighed = {
    count: early ? count : undefined,
    inline: early ? inline : undefined,
    matched: early ? matched : undefined,
    refusal: undefined,
    padding: () => refused,
  };
  try {
    return { result: read(), nodes: blocks + inlines, stopped };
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
      (
        events: readonly Event[],
        context: GuardContext,
        labelResolved?: boolean,
        streaming?: boolean
      ) => weighed?.inline?.(events, context, labelResolved, streaming),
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

export function refusedPadding(): PaddingRefusal | undefined {
  return weighed?.padding();
}

export function waitingRefusal(): Error | undefined {
  return weighed?.refusal;
}
