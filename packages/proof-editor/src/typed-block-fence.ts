import { directiveToMarkdown } from "mdast-util-directive";
import type { Handle, Options } from "mdast-util-to-markdown";

const LINE_ENDING = /\r\n?|\n/;
const CLOSING_LINE = /^ {0,3}(:{3,})[\t ]*$/;

function longestClosingLine(lines: readonly string[]): number {
  let longest = 0;
  for (const line of lines) longest = Math.max(longest, CLOSING_LINE.exec(line)?.[1].length ?? 0);
  return longest;
}

function outlastingItsLines(handle: Handle): Handle {
  const fenced: Handle = (...args) => {
    const written = handle(...args);
    const fence = written.length - written.replace(/^:+/, "").length;
    const body = written.split(LINE_ENDING).slice(1, -1);
    const missing = ":".repeat(Math.max(0, longestClosingLine(body) + 1 - fence));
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
