import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { changesParagraph } from "./hard-break-before-html.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type InlineCode = Parameters<typeof defaultHandlers.inlineCode>[0];
type Paragraph = Parameters<typeof defaultHandlers.paragraph>[0];

const UNSETTLED = "\uDC00";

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

export function withCodeBreaksSettled(written: string, state: State): string {
  const [first = "", ...later] = written.split(UNSETTLED);
  const quoted = state.stack.includes("blockquote");
  let settled = first;
  for (const part of later) {
    const [lineEnding = ""] = /^\r?\n?/.exec(part) ?? [];
    const line = part.slice(lineEnding.length);
    const above = settled.slice(Math.max(settled.lastIndexOf("\n"), settled.lastIndexOf("\r")) + 1);
    const [next = ""] = line.split(/[\n\r]/, 1);
    settled += changesParagraph(next, above, quoted) ? ` ${line}` : lineEnding + line;
  }
  return settled;
}

function paragraphHandler(
  node: Paragraph,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  return withCodeBreaksSettled(defaultHandlers.paragraph(node, parent, state, info), state);
}

export const codeSpanHandlers = {
  inlineCode: inlineCodeHandler,
  paragraph: paragraphHandler,
};
