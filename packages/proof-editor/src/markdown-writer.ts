import { defaultHandlers, type Handle, type State } from "mdast-util-to-markdown";
import { autolinkHandlers } from "./autolink-address.js";
import { directiveLikeLineHandlers } from "./directive-like-lines.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { noteFootnotes, readInPlace } from "./engine-reader.js";
import { forgetWrittenHtml, hardBreakHandlers } from "./hard-break-before-html.js";
import { proofMarkHandler } from "./proof-mark-writer.js";
import { withoutEmptyTexts } from "./without-empty-texts.js";

type Root = Parameters<typeof defaultHandlers.root>[0];
type Attention = "strong" | "emphasis";

const plainText: Handle = (node, _parent, state, info) =>
  /\s$/.test(node.value) && !/[*_\\]/.test(node.value) ? node.value : state.safe(node.value, info);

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

function plainly(state: State, write: () => string): string {
  const { text, strong, emphasis } = state.handlers;
  Object.assign(state.handlers, PLAIN);
  try {
    return write();
  } finally {
    Object.assign(state.handlers, { text, strong, emphasis });
  }
}

function plainWhereItReadsAlike(handle: Handle): Handle {
  return (node, parent, state, info) => {
    const write = () => handle(node, parent, state, info);
    const plain = plainly(state, write);
    forgetWrittenHtml(state);
    const escaped = write();
    if (plain === escaped) return plain;
    const reading = (written: string) => readInPlace(written, node, parent, state);
    return reading(plain) === reading(escaped) ? plain : escaped;
  };
}

const rootHandler: Handle = (node: Root, parent, state, info) => {
  const document = withoutEmptyTexts(node);
  noteFootnotes(document, state, info);
  return hardBreakHandlers.root(document, parent, state, info);
};

/**
 * What both engines write Markdown with: the live editor lays it over Milkdown's own settings and
 * the headless engine gives it to remark. A handler for one kind of node stands in a module of its
 * own and is only listed here.
 *
 * `paragraph`, which each table cell holds, and `heading` write their words in two spellings, the one
 * that leaves text before a mark as typed and the one that escapes it, and keep the plain one where
 * the engines read both alike.
 */
export const markdownWriterSettings = {
  handlers: {
    proofMark: proofMarkHandler,
    dispatchMark: dispatchMarkHandler,
    ...hardBreakHandlers,
    ...autolinkHandlers,
    root: rootHandler,
    paragraph: plainWhereItReadsAlike(directiveLikeLineHandlers.paragraph),
    heading: plainWhereItReadsAlike(directiveLikeLineHandlers.heading),
  },
  join: [nonInterruptingSublistJoin],
};
