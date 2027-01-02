import type { Handle } from "mdast-util-to-markdown";

const UNSETTLED = "\uDC01";
const UNSETTLED_BACKSLASH = /\uDC01(&#x)?/gu;
const LAST_AFTER_BACKSLASH = /(?<!\\)((?:\\\\)*\\)([^!-/:-@[-`{-~])$/u;
const HAS_NO_REFERENCE = /(?![\t\n\f\r])\p{Cc}|\p{Noncharacter_Code_Point}/u;
const HOLD = "\uDC02\uDC02";
const HELD_CHARACTER =
  /(?:(\uDC02|&#xDC02;)\uDC02)?(.)\uDC02(\uDC02|&#xDC02;)|(\uDC02|&#xDC02;)\uDC02(.)/gu;
const HOLDS_AT_THE_EDGES = /^\uDC02\uDC02|\uDC02\uDC02$/gu;

function coded(character: string): string {
  if (HAS_NO_REFERENCE.test(character)) return character;
  return `&#x${character.codePointAt(0)?.toString(16).toUpperCase()};`;
}

function holdFor(character = ""): string {
  return character.length > 1 || HAS_NO_REFERENCE.test(character) ? HOLD : "";
}

export function withEdgesHeld(written: string): string {
  const [first] = written;
  return holdFor(first) + written + holdFor([...written.slice(-2)].at(-1));
}

export function withoutHolds(written: string): string {
  return written.replace(HOLDS_AT_THE_EDGES, "");
}

const textHandler: Handle = (node, _parent, state, info) => {
  const written = state.safe(node.value, info);
  return withEdgesHeld(
    /^[*_~]/.test(info.after) ? written.replace(LAST_AFTER_BACKSLASH, `$1${UNSETTLED}$2`) : written
  );
};

export function withCodedNeighboursSettled(handle: Handle): Handle {
  return (node, parent, state, info) =>
    handle(node, parent, state, info)
      .replace(HELD_CHARACTER, (_, ahead, before, behind, alone, after) => {
        const character = before ?? after;
        return `${ahead}${behind}${alone}`.includes("&") ? coded(character) : character;
      })
      .replace(UNSETTLED_BACKSLASH, (_, code) => (code === undefined ? "" : `\\${code}`));
}

export const codedNeighbourHandlers = { text: textHandler };
