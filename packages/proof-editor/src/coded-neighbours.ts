import type { Handle } from "mdast-util-to-markdown";

const UNSETTLED = "\uDC01";
const UNSETTLED_BACKSLASH = /\uDC01(&#x)?/gu;
const LAST_AFTER_BACKSLASH = /(?<!\\)((?:\\\\)*\\)([^!-/:-@[-`{-~])$/u;
const PAIR_WITH_CODED_HALF =
  /([\uD800-\uDBFF])&#x(D[C-F][\dA-F]{2});|&#x(D[89AB][\dA-F]{2});([\uDC00-\uDFFF])/g;

const textHandler: Handle = (node, _parent, state, info) => {
  const written = state.safe(node.value, info);
  return /^[*_~]/.test(info.after)
    ? written.replace(LAST_AFTER_BACKSLASH, `$1${UNSETTLED}$2`)
    : written;
};

function unitOf(half: string): string {
  return half.length === 1 ? half : String.fromCharCode(Number.parseInt(half, 16));
}

export function withCodedNeighboursSettled(handle: Handle): Handle {
  return (node, parent, state, info) =>
    handle(node, parent, state, info)
      .replace(PAIR_WITH_CODED_HALF, (_, high, codedLow, codedHigh, low) => {
        const character = unitOf(high ?? codedHigh) + unitOf(codedLow ?? low);
        return `&#x${character.codePointAt(0)?.toString(16).toUpperCase()};`;
      })
      .replace(UNSETTLED_BACKSLASH, (_, code) => (code === undefined ? "" : `\\${code}`));
}

export const codedNeighbourHandlers = { text: textHandler };
