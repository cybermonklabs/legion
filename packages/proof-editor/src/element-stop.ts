/** The strict read folds committed block/line facts before native inline tokens. Keeping counts
 *  instead of events lets a stopped read name its guard without constructing another tree. */
import type { Event, ParseContext, TokenizeContext } from "micromark-util-types";
import { blockNestingRefusal } from "./block-nesting.js";
import type { ElementBudget } from "./element-budget.js";

export class EarlyElementStop extends Error {
  constructor(
    readonly at: number,
    readonly phase: "block" | "inline",
    readonly blockRefusalAt: number | undefined,
    readonly needsNestingRead: boolean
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

export function weighing<T>(budget: ElementBudget, from: number, early: boolean, read: () => T): T {
  const outer = weighed;
  let blocks = 0;
  let inlines = 0;
  let directives = 0;
  let inlineNestingPossible = false;
  let parser: ParseContext | undefined;
  const reached = new Map<string, number>();
  const inlineCounts = new WeakMap<GuardContext, InlineCount>();
  const charge = (phase: "block" | "inline", at: number, units: number): void => {
    if (at < from || units === 0) return;
    if (phase === "block") blocks += units;
    else inlines += units;
    if (blocks + inlines > 2 * budget.remaining) {
      throw new EarlyElementStop(
        at,
        phase,
        parser === undefined ? undefined : blockNestingRefusal(parser),
        directives > 0 || (phase === "inline" && inlineNestingPossible)
      );
    }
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
      case "blockQuote":
      case "gfmFootnoteDefinition":
        charge("block", at, 1);
        break;
      case "tableRow":
        charge("block", at, units);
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
    return read();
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
