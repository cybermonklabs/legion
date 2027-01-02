import {
  noteFootnoteReferences,
  noteFootnotesThatSpaceItems,
  withFootnoteListsOpened,
} from "./footnote-writer.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";

type RootHandler = typeof hardBreakHandlers.root;

function rootHandler(...[root, parent, state, info]: Parameters<RootHandler>): string {
  const document = withFootnoteListsOpened(root, state);
  const write = (part: typeof root) => hardBreakHandlers.root(part, parent, state, info);
  const { bulletLastUsed } = state;
  noteFootnoteReferences(document, state);
  noteFootnotesThatSpaceItems(document, write);
  state.bulletLastUsed = bulletLastUsed;
  return write(document);
}

export const rootHandlers = { root: rootHandler };
