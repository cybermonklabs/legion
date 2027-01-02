import { defaultHandlers, type Handle, type State } from "mdast-util-to-markdown";
import {
  directiveLikeLineHandlers,
  lastLineOf,
  paragraphLineReadsAsDirective,
} from "./directive-like-lines.js";
import { changesParagraph } from "./hard-break-before-html.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type InlineCode = Parameters<typeof defaultHandlers.inlineCode>[0];

const UNSETTLED = "\uDC00";
const UNSETTLED_BREAK = /\uDC00(?=[\n\r])/u;

function inlineCodeHandler(node: InlineCode, parent: Parent | undefined, state: State): string {
  if (state.stack.includes("tableCell")) {
    return defaultHandlers.inlineCode(node, parent, state).replaceAll("|", "\\|");
  }
  if (!state.stack.includes("paragraph")) return defaultHandlers.inlineCode(node, parent, state);
  const { unsafe } = state;
  state.unsafe = [];
  const written = defaultHandlers.inlineCode(node, parent, state);
  state.unsafe = unsafe;
  return written.replace(/\r\n|\n|\r/g, `${UNSETTLED}$&`);
}
inlineCodeHandler.peek = defaultHandlers.inlineCode.peek;

function endsParagraph(line: string, above: string, quoted: boolean): boolean {
  return (
    line.trimStart().startsWith(":::") ||
    paragraphLineReadsAsDirective(line, quoted) ||
    changesParagraph(line, above, quoted)
  );
}

function withCodeBreaksSettled(
  written: string,
  paragraph: unknown,
  parent: Parent | undefined,
  state: State
): string {
  const [first = "", ...later] = written.split(UNSETTLED_BREAK);
  const quoted = state.stack.includes("blockquote");
  let settled = first;
  for (const part of later) {
    const [lineEnding = ""] = /^\r?\n?/.exec(part) ?? [];
    const line = part.slice(lineEnding.length);
    const above = lastLineOf(settled, paragraph, parent);
    const [next = ""] = line.split(/[\n\r]/, 1);
    settled += endsParagraph(next, above, quoted) ? ` ${line}` : lineEnding + line;
  }
  return settled;
}

const paragraphHandler: Handle = (node, parent, state, info) =>
  withCodeBreaksSettled(
    directiveLikeLineHandlers.paragraph(node, parent, state, info),
    node,
    parent,
    state
  );

export const codeSpanHandlers = {
  inlineCode: inlineCodeHandler,
  paragraph: paragraphHandler,
};
