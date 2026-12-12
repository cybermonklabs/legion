/** The strict read folds its parse guard from committed container/line facts, then the native
 *  inline tokens before text and attention resolution rewrite them. It retains counts, not a
 *  second tree or a list of charges. Schema refusals wait for the completed tree's weight. */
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

interface WeighedRead {
  readonly count: ((kind: string, at: number, units: number, parser?: ParseContext) => void) | undefined;
  readonly inline: ((events: readonly Event[], context: TokenizeContext) => void) | undefined;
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
  const charge = (phase: "block" | "inline", at: number, units: number): void => {
    if (at < from || units === 0) return;
    if (phase === "block") blocks += units;
    else inlines += units;
    if (blocks + inlines > 2 * budget.remaining) {
      throw new EarlyElementStop(
        at, phase, parser === undefined ? undefined : blockNestingRefusal(parser),
        directives > 0 || (phase === "inline" && inlineNestingPossible)
      );
    }
  };
  const count = (kind: string, at: number, units: number, context?: ParseContext): void => {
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
  const inline = (events: readonly Event[], context: TokenizeContext): void => {
    parser = context.parser;
    let pending = 0;
    let nested = 0;
    let previousDataEnd = -1;
    for (let index = 0; index < events.length; index++) {
      const event = events[index];
      if (event === undefined) continue;
      const [kind, token] = event;
      const atom = token.type === "codeText" || token.type === "autolink" || token.type === "htmlText" || token.type === "link" || token.type === "image";
      if (kind === "exit") {
        if (atom) nested--;
        continue;
      }
      if ((token.type === "attentionSequence" && token._open) || token.type === "labelLink" || token.type === "labelImage" || atom) inlineNestingPossible = true;
      if (nested > 0) {
        if (atom) nested++;
        continue;
      }
      const at = token.start.offset;
      if (token.type === "lineEnding" || token.type === "hardBreakTrailing") {
        if (index + 2 < events.length) charge("inline", token.end.offset, pending);
        pending = 0;
        previousDataEnd = -1;
      } else if (token.type === "data" || token.type === "characterEscape" || token.type === "characterReference" || token.type === "hardBreakEscape" || (token.type === "attentionSequence" && !token._open && !token._close)) {
        if (previousDataEnd !== at && pending > 0) charge("inline", at, pending);
        pending = 1;
        previousDataEnd = token.end.offset;
      } else if (token.type === "attentionSequence" || token.type === "strikethroughSequenceTemporary" || token.type === "labelLink" || token.type === "labelImage" || token.type === "labelEnd") {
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
  };
  weighed = { count: early ? count : undefined, inline: early ? inline : undefined, refusal: undefined };
  try {
    return read();
  } finally {
    weighed = outer;
  }
}

export const elementCountExtension = {
  elementCount: {
    null: [(kind: string, at: number, units: number, parser?: ParseContext) => weighed?.count?.(kind, at, units, parser)],
  },
  elementGuard: {
    null: [(events: readonly Event[], context: TokenizeContext) => weighed?.inline?.(events, context)],
  },
};

export function afterElementWeight(check: () => void): void {
  const read = weighed;
  if (read?.refusal !== undefined) return;
  try {
    check();
  } catch (error) {
    if (read === undefined || !(error instanceof Error) || Object.getPrototypeOf(error) !== Error.prototype) {
      throw error;
    }
    read.refusal = error;
  }
}

export function waitingRefusal(): Error | undefined {
  return weighed?.refusal;
}
