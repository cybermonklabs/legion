import { defaultHandlers, type Handle, type State } from "mdast-util-to-markdown";
import { attention } from "micromark-core-commonmark";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { classifyCharacter } from "micromark-util-classify-character";
import type {
  Code,
  Construct,
  Extension,
  State as Step,
  TokenizeContext,
  Tokenizer,
} from "micromark-util-types";
import type { Processor } from "unified";
import { held, settled } from "./coded-neighbours.js";

const NEXT_LINE = 0x85;
const LETTER = undefined;
const SPACE = 1;
const SYMBOL = 2;

type Kind = ReturnType<typeof classifyCharacter>;
type Parents = Parameters<Handle>[1];

function isSymbolOfTwoUnits(units: string): boolean {
  return units.length === 2 && /^[\p{P}\p{S}]$/u.test(units);
}

function isHalf(code: Code): code is NonNullable<Code> {
  return code !== null && code >= 0xd800 && code <= 0xdfff;
}

function kindOf(context: TokenizeContext, code: Code, unitsBack: 0 | 2): Kind {
  if (code === NEXT_LINE) return SPACE;
  if (!isHalf(code)) return classifyCharacter(code);
  const now = context.now();
  const first = Math.max(now._bufferIndex, 0) - unitsBack;
  if (first < 0) return LETTER;
  const units = context.sliceSerialize({
    start: { ...now, _bufferIndex: first },
    end: { ...now, _bufferIndex: first + 2 },
  });
  return isSymbolOfTwoUnits(units) ? SYMBOL : LETTER;
}

function besideWholeCharacters(
  construct: Construct,
  neighboursThatFlank: (context: TokenizeContext) => readonly Code[]
): Construct {
  const tokenize: Tokenizer = function (effects, ok, nok) {
    const { previous } = this;
    const before = kindOf(this, previous, 2);
    const decide: Step = (code) => {
      if (isHalf(previous) || isHalf(code)) {
        const after = kindOf(this, code, 0);
        const flanking = neighboursThatFlank(this);
        const opens = !after || (after === SYMBOL && !!before) || flanking.includes(code);
        const closes = !before || (before === SYMBOL && !!after) || flanking.includes(previous);
        const sequence = this.events[this.events.length - 1][1];
        const strict = this.sliceSerialize(sequence).startsWith("_");
        sequence._open = opens && (!strict || !!before || !closes);
        sequence._close = closes && (!strict || !!after || !opens);
      }
      return ok(code);
    };
    return construct.tokenize.call(this, effects, decide, nok);
  };
  return { ...construct, tokenize };
}

const wholeAttention = besideWholeCharacters(
  attention,
  (context) => context.parser.constructs.attentionMarkers.null ?? []
);
const wholeStrikethrough = besideWholeCharacters(
  gfmStrikethrough().text?.[126] as Construct,
  () => []
);

const wholeCharacterSyntax: Extension = {
  text: { 42: wholeAttention, 95: wholeAttention, 126: wholeStrikethrough },
};

export function remarkWholeCharacters(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push(wholeCharacterSyntax);
}

function textBeside(parent: Parents, state: State, step: -1 | 1): string {
  const index = state.indexStack[state.indexStack.length - 1];
  const sibling = parent?.children[index + step];
  return sibling?.type === "text" ? sibling.value : "";
}

function isCoded(outside: string, outsideUnit: string, inside: string, decided: boolean): boolean {
  if (isSymbolOfTwoUnits(outside)) return false;
  if (!isSymbolOfTwoUnits(inside)) return decided;
  return classifyCharacter(outsideUnit.charCodeAt(0)) === LETTER;
}

function markHandler(write: Handle, fence: string): Handle {
  const handle: Handle = (node, parent, state, info) => {
    const within: State = Object.create(state, {
      containerPhrasing: {
        value: (...phrasing: Parameters<State["containerPhrasing"]>) =>
          held(state.containerPhrasing(...phrasing), fence),
      },
    });
    const written = write(node, parent, within, info);
    const words = settled(written.slice(fence.length, -fence.length));
    const decided = within.attentionEncodeSurroundingInfo;
    state.attentionEncodeSurroundingInfo = {
      before:
        info.before !== "" &&
        isCoded(
          textBeside(parent, state, -1).slice(-2),
          info.before.slice(-1),
          words.slice(0, 2),
          decided?.before ?? false
        ),
      after: isCoded(
        textBeside(parent, state, 1).slice(0, 2),
        info.after.slice(0, 1),
        words.slice(-2),
        decided?.after ?? false
      ),
    };
    return fence + words + fence;
  };
  return Object.assign(handle, { peek: () => fence.charAt(0) });
}

export const wholeCharacterHandlers = {
  strong: markHandler(defaultHandlers.strong, "**"),
  emphasis: markHandler(defaultHandlers.emphasis, "*"),
  delete: markHandler(defaultHandlers.strong, "~~"),
};
