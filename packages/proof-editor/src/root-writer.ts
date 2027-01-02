import { noteFootnoteReferences } from "./footnote-writer.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";

type RootHandler = typeof hardBreakHandlers.root;

function rootHandler(...args: Parameters<RootHandler>): string {
  const [node, , state] = args;
  noteFootnoteReferences(node, state);
  return hardBreakHandlers.root(...args);
}

export const rootHandlers = { root: rootHandler };
