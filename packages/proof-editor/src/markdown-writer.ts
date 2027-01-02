import type { defaultHandlers, Handle, State } from "mdast-util-to-markdown";
import { autolinkHandlers } from "./autolink-address.js";
import { codeSpanHandlers } from "./code-span-breaks.js";
import {
  codedNeighbourHandlers,
  withCodedNeighboursSettled,
  withEdgesHeld,
} from "./coded-neighbours.js";
import { directiveLikeLineHandlers } from "./directive-like-lines.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { blankBeforeClosingFenceJoin, nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import {
  footnoteHandlers,
  noteFootnoteReferences,
  noteFootnotesThatSpaceItems,
  withFootnoteListsOpened,
} from "./footnote-writer.js";
import { forgetWrittenHtml, hardBreakHandlers } from "./hard-break-before-html.js";
import { proofMarkHandler } from "./proof-mark-writer.js";
import {
  keepSpacingBelowFootnotes,
  quotedListHandlers,
  quotedListJoin,
} from "./quoted-list-spacing.js";
import { tableHandlers } from "./table-writer.js";
import { asHeld, footnotesOf, noteFootnotes, readInPlace, sameWords } from "./trial-reading.js";
import { wholeCharacterHandlers } from "./whole-characters.js";
import { withoutEmptyTexts } from "./without-empty-texts.js";

type Root = Parameters<typeof defaultHandlers.root>[0];
type Attention = "strong" | "emphasis";

const plainText: Handle = (node, _parent, state, info) =>
  withEdgesHeld(
    /\s$/.test(node.value) && !/[*_\\\r]/.test(node.value)
      ? node.value
      : state.safe(node.value, info)
  );

function plainAttention(construct: Attention, width: number): Handle {
  const markerOf = (node: { marker?: string }) => node.marker || "*";
  const handle: Handle = (node, _parent, state, info) => {
    const marker = markerOf(node);
    const fence = marker.repeat(width);
    const exit = state.enter(construct);
    const tracker = state.createTracker(info);
    const opened = tracker.move(fence);
    const words = state.containerPhrasing(node, {
      ...tracker.current(),
      before: opened,
      after: marker,
    });
    exit();
    return opened + words + fence;
  };
  return Object.assign(handle, { peek: markerOf });
}

const PLAIN = {
  text: plainText,
  strong: plainAttention("strong", 2),
  emphasis: plainAttention("emphasis", 1),
};

export function plainly(state: State, write: () => string): string {
  const { text, strong, emphasis } = state.handlers;
  Object.assign(state.handlers, PLAIN);
  try {
    return write();
  } finally {
    Object.assign(state.handlers, { text, strong, emphasis });
  }
}

function readsOrFails(reading: () => boolean): boolean {
  try {
    return reading();
  } catch {
    return false;
  }
}

function plainWhereItReadsRight(handle: Handle): Handle {
  return (node, parent, state, info) => {
    const write = () => handle(node, parent, state, info);
    const escaped = write();
    if (!/[\\&*]/.test(escaped)) return escaped;
    forgetWrittenHtml(state);
    const plain = plainly(state, write);
    if (plain === escaped) return plain;
    const footnotes = footnotesOf(state);
    const keepsPlain = readsOrFails(() => {
      const readPlain = readInPlace(plain, node, parent, footnotes);
      if (sameWords(readPlain[0], asHeld(node, parent))) return true;
      const readEscaped = readInPlace(escaped, node, parent, footnotes);
      return JSON.stringify(readPlain) === JSON.stringify(readEscaped);
    });
    return keepsPlain ? plain : escaped;
  };
}

export function preparedRoot(write: Handle): Handle {
  return (node: Root, parent, state, info) => {
    const document = withFootnoteListsOpened(withoutEmptyTexts(node), state);
    const { bulletLastUsed } = state;
    noteFootnoteReferences(document, state);
    noteFootnotes(document, state, info);
    noteFootnotesThatSpaceItems(document, (part) => write(part, parent, state, info));
    state.bulletLastUsed = bulletLastUsed;
    forgetWrittenHtml(state);
    keepSpacingBelowFootnotes(state);
    return write(document, parent, state, info).replace(/^\uFEFF/, "&#xFEFF;");
  };
}

export const everyEscapeHandlers = {
  paragraph: withCodedNeighboursSettled(codeSpanHandlers.paragraph),
  heading: withCodedNeighboursSettled(directiveLikeLineHandlers.heading),
};

export const markdownWriterSettings = {
  handlers: {
    proofMark: proofMarkHandler,
    dispatchMark: dispatchMarkHandler,
    ...hardBreakHandlers,
    ...autolinkHandlers,
    ...codedNeighbourHandlers,
    ...wholeCharacterHandlers,
    ...codeSpanHandlers,
    ...footnoteHandlers,
    ...tableHandlers,
    ...quotedListHandlers,
    root: preparedRoot(hardBreakHandlers.root),
    paragraph: plainWhereItReadsRight(everyEscapeHandlers.paragraph),
    heading: plainWhereItReadsRight(everyEscapeHandlers.heading),
  },
  join: [nonInterruptingSublistJoin, blankBeforeClosingFenceJoin, quotedListJoin],
  unsafe: [
    { character: "\r", inConstruct: "phrasing" as const, notInConstruct: "reference" as const },
  ],
};
