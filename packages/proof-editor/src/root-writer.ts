import { noteFootnoteReferences, noteFootnotesThatSpaceItems } from "./footnote-writer.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";

type RootHandler = typeof hardBreakHandlers.root;

function rootHandler(...args: Parameters<RootHandler>): string {
  const [node, parent, state, info] = args;
  const { bulletLastUsed } = state;
  noteFootnoteReferences(node, state);
  noteFootnotesThatSpaceItems(node, (block) =>
    hardBreakHandlers.root({ ...node, children: [block] } as typeof node, parent, state, info)
  );
  state.bulletLastUsed = bulletLastUsed;
  return hardBreakHandlers.root(...args);
}

export const rootHandlers = { root: rootHandler };
