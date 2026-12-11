/**
 * Writes an autolink's text as it is between `<` and `>`, with no escape inside the brackets, so
 * that both readers read it back as that link.
 *
 * mdast-util-to-markdown's own link handler writes every link, and decides which it writes as
 * autolinks. It writes an autolink's text through `containerPhrasing` and the writer's `text`
 * handler, which escapes it with `safe`: a backslash goes before each backslash that ASCII
 * punctuation follows, the closing `>` included, and CommonMark and GFM read no escape inside
 * `<…>`. So while upstream's handler writes a link, `linkHandler` puts a `text` handler of its own
 * in the writer's place. It writes a text as it is where `autolink`, the construct upstream enters
 * for an autolink, is the top of the stack, and hands any other text to the writer's own `text`
 * handler: Milkdown's in `./lib`, upstream's in `./lib-headless`.
 *
 * In a table cell, a link whose address holds `|` is written in upstream's bracketed form, where
 * gfm-table escapes the pipe: bare inside `<…>` the pipe ends the cell, and escaped there the
 * backslash is part of the address to both readers. The Go renderer writes it so
 * (`isAngleURLLink` in packages/envoy/internal/dispatch/pmdoc/render.go). While upstream's handler
 * writes or peeks such a link, `resourceLink` is set, so it brackets the link.
 *
 * This depends on upstream's handler entering `autolink` on an emptied stack, so that `autolink`
 * is the top of the stack while it writes an autolink's text; the rows of
 * src/tests/autolink-backslash.test.ts hold it to that. A release whose handler does not leaves
 * that text to the writer's own `text` handler, which doubles a backslash before `>`, and those
 * rows fail.
 * Writer only: a parse runs no handler.
 * `./lib` and `./lib-headless` spread `autolinkHandlers`, which holds the `link` handler, in their
 * markdown writer's `handlers`.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

/** `write`'s answer, with `resourceLink` set while it runs where `node` is a link in a table cell
 *  whose address holds `|`, so that upstream's handler writes it in the bracketed form. */
function bracketingPipes(node: Link, state: State, write: () => string): string {
  if (!(state.stack.includes("tableCell") && node.url.includes("|"))) return write();
  const resourceLink = state.options.resourceLink;
  state.options.resourceLink = true;
  try {
    return write();
  } finally {
    state.options.resourceLink = resourceLink;
  }
}

/** remark-stringify `link` handler: upstream's (`bracketingPipes`). While it runs, the writer's
 *  `text` handler writes a text as it is where `autolink` is the top of the stack, and any other
 *  text as the writer's own `text` handler writes it. */
function linkHandler(node: Link, parent: Parent | undefined, state: State, info: Info): string {
  const handlers = state.handlers;
  const ownText = handlers.text;
  handlers.text = (text: Text, textParent: Parent | undefined, textState: State, textInfo: Info) =>
    textState.stack.at(-1) === "autolink"
      ? text.value
      : ownText(text, textParent, textState, textInfo);
  try {
    return bracketingPipes(node, state, () => defaultHandlers.link(node, parent, state, info));
  } finally {
    handlers.text = ownText;
  }
}

/** The first character `linkHandler` writes for `node`: upstream's peek (`bracketingPipes`). The
 *  text before a link is escaped by it: a `!` before `[` would open an image, and before `<` opens
 *  nothing. */
function linkPeek(node: Link, parent: Parent | undefined, state: State): string {
  return bracketingPipes(node, state, () => defaultHandlers.link.peek(node, parent, state));
}
linkHandler.peek = linkPeek;

/** The `link` handler of a markdown writer. */
export const autolinkHandlers = {
  link: linkHandler,
};
