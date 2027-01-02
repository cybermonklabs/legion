import { directiveToMarkdown } from "mdast-util-directive";
import type { Handle, Options } from "mdast-util-to-markdown";

const LINE_ENDING = /\r\n?|\n/;
const LINE_OF_COLONS = /^([\t ]*)(:{3,})[\t ]*$/;
const WIDEST_INDENT_OF_A_FENCE = 3;

function widthFrom(column: number, indent: string): number {
  let end = column;
  for (const blank of indent) end += blank === "\t" ? 4 - (end % 4) : 1;
  return end - column;
}

function longestClosingLine(lines: readonly string[], column: number): number {
  let longest = 0;
  for (const line of lines) {
    const [, indent = "", colons = ""] = LINE_OF_COLONS.exec(line) ?? [];
    if (widthFrom(column, indent) <= WIDEST_INDENT_OF_A_FENCE)
      longest = Math.max(longest, colons.length);
  }
  return longest;
}

function outlastingItsLines(handle: Handle): Handle {
  const fenced: Handle = (node, parent, state, info) => {
    const written = handle(node, parent, state, info);
    const fence = written.length - written.replace(/^:+/, "").length;
    const body = written.split(LINE_ENDING).slice(1, -1);
    const missing = ":".repeat(Math.max(0, longestClosingLine(body, info.lineShift) + 1 - fence));
    return missing + written + missing;
  };
  return Object.assign(fenced, handle);
}

export function typedBlocksToMarkdown(): Options {
  const directives = directiveToMarkdown();
  const handlers = directives.handlers ?? {};
  return {
    ...directives,
    handlers: {
      ...handlers,
      containerDirective: outlastingItsLines(handlers.containerDirective as Handle),
    },
  };
}
