/**
 * Writes a link whose text is its own address as an autolink, `<`, the address and `>`, with no
 * escape inside the brackets, so that both readers read it back as that link.
 *
 * mdast-util-to-markdown's own link handler writes the same links as autolinks, but it writes the
 * text through `containerPhrasing`, whose `safe` puts a backslash before each backslash that ASCII
 * punctuation follows, the closing `>` included. CommonMark and GFM read no escape inside `<…>`,
 * so `https://x.y/a\` was written `<https://x.y/a\\>` and read back as `https://x.y/a\\`. That
 * handler also empties the writer's stack while it writes an autolink, which takes gfm-table's
 * escape of `|` in a table cell out of scope, so a pipe of the address ends the cell; an escaped
 * `\|` inside `<…>` would be part of the address to both readers. So in a table cell a link whose
 * text holds `|` is written in the bracketed form, where the pipes are escaped, as the Go renderer
 * writes it (`isAngleURLLink` in packages/envoy/internal/dispatch/pmdoc/render.go).
 *
 * Which links are written as autolinks stays upstream's choice (`formatLinkAsAutolink`), and every
 * other link is written by upstream's handler, as before.
 * Writer only: a parse runs no handler.
 * `./lib` and `./lib-headless` spread `autolinkHandlers`, which holds the `link` handler, in their
 * markdown writer's `handlers`.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

/**
 * Whether upstream's link handler writes `node` as an autolink: `formatLinkAsAutolink` of
 * mdast-util-to-markdown 2.1.2 (lib/util/format-link-as-autolink.js), which the package does not
 * export, deciding as it does. Upstream compares mdast-util-to-string's `toString` of the link
 * with its url; for a link holding one text node, the only link that passes, that is the text
 * node's value, which this copy compares instead.
 */
function formatLinkAsAutolink(node: Link, state: State): node is Link & { children: [Text] } {
  const only = node.children?.length === 1 ? node.children[0] : undefined;
  return Boolean(
    !state.options.resourceLink &&
      node.url &&
      !node.title &&
      only?.type === "text" &&
      // The text is the url, or the url less `mailto:`.
      (only.value === node.url || `mailto:${only.value}` === node.url) &&
      // The url starts with a scheme.
      /^[a-z][a-z+.-]+:/i.test(node.url) &&
      // An autolink holds no ASCII control character, which no escape or character reference
      // writes there, no space, no `<` and no `>`.
      !/[\0- <>\u007F]/.test(node.url)
  );
}

/** The address `node` is written with between `<` and `>`: the text of a link upstream writes as
 *  an autolink, except one in a table cell whose text holds `|`, which no autolink keeps (bare,
 *  the pipe ends the cell; escaped, the backslash is part of the address). Nothing for any other
 *  link. */
function autolinkAddress(node: Link, state: State): string | undefined {
  if (!formatLinkAsAutolink(node, state)) return undefined;
  const address = node.children[0].value;
  return address.includes("|") && state.stack.includes("tableCell") ? undefined : address;
}

/** remark-stringify `link` handler: a link upstream writes as an autolink is written `<`, its text
 *  and `>`, the text as it is (`autolinkAddress`), and one in a table cell whose text holds `|`
 *  in upstream's bracketed form, as upstream writes it with `resourceLink` set. Every other link
 *  is written by upstream's handler. */
function linkHandler(node: Link, parent: Parent | undefined, state: State, info: Info): string {
  const address = autolinkAddress(node, state);
  if (address !== undefined) return state.createTracker(info).move(`<${address}>`);
  if (!formatLinkAsAutolink(node, state)) return defaultHandlers.link(node, parent, state, info);
  const resourceLink = state.options.resourceLink;
  state.options.resourceLink = true;
  try {
    return defaultHandlers.link(node, parent, state, info);
  } finally {
    state.options.resourceLink = resourceLink;
  }
}

/** The first character `linkHandler` writes for `node`: `<` for an autolink, `[` for the
 *  bracketed form. The text before a link is escaped by it: a `!` before `[` would open an image,
 *  and before `<` opens nothing. */
function linkPeek(node: Link, _parent: Parent | undefined, state: State): string {
  return autolinkAddress(node, state) === undefined ? "[" : "<";
}
linkHandler.peek = linkPeek;

/** The `link` handler of a markdown writer. */
export const autolinkHandlers = {
  link: linkHandler,
};
