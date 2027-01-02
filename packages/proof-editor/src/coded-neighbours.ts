import type { Handle, State } from "mdast-util-to-markdown";

const UNSETTLED = "\uDC01";
const UNSETTLED_BACKSLASH = /\uDC01(&#x)?/gu;
const LAST_AFTER_BACKSLASH = /(?<!\\)((?:\\\\)*\\)([^!-/:-@[-`{-~])$/u;
const HAS_NO_REFERENCE = /(?![\t\n\f\r])\p{Cc}|\p{Noncharacter_Code_Point}/u;
const OPEN = "\uDC02\uDC02";
const CLOSE = "\uDC03\uDC03";
const CHARACTER = "[\\uD800-\\uDBFF][\\uDC00-\\uDFFF]|[^]";
const EDGE = "(?:(&#x[\\dA-F]+;)|[^])";
const HELD_CHARACTER = new RegExp(
  `${EDGE}${OPEN}(${CHARACTER})(?:${CLOSE}${EDGE})?|(${CHARACTER})${CLOSE}${EDGE}`,
  "g"
);

function coded(character: string): string {
  if (HAS_NO_REFERENCE.test(character)) return character;
  return `&#x${character.codePointAt(0)?.toString(16).toUpperCase()};`;
}

function isHeld(character: string): boolean {
  return character.length > 1 || HAS_NO_REFERENCE.test(character);
}

export function held(written: string, after: string): string {
  const [first = ""] = written;
  const last = [...written.slice(-2)].at(-1) ?? "";
  const words = /^[*_~]/.test(after)
    ? written.replace(LAST_AFTER_BACKSLASH, `$1${UNSETTLED}$2`)
    : written;
  return (
    (isHeld(first) ? first.charAt(0) + OPEN : "") +
    words +
    (isHeld(last) ? CLOSE + last.slice(-1) : "")
  );
}

export function settled(written: string): string {
  return written
    .replace(HELD_CHARACTER, (_, before, opening, between, closing, after) =>
      (before ?? between ?? after) === undefined ? (opening ?? closing) : coded(opening ?? closing)
    )
    .replace(UNSETTLED_BACKSLASH, (_, code) => (code === undefined ? "" : `\\${code}`));
}

const holdingStates = new WeakSet<State>();

export function holdCodedNeighbours(state: State): void {
  if (holdingStates.has(state)) return;
  holdingStates.add(state);
  const { handle, containerPhrasing } = state;
  const holding: Handle = (node, parent, inner, info) => {
    const written = handle(node, parent, inner, info);
    return node.type === "text" ? held(written, info.after) : written;
  };
  state.handle = Object.assign(holding, handle);
  state.containerPhrasing = (parent, info) => settled(containerPhrasing.call(state, parent, info));
}
