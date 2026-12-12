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
 * (`isAngleURLLink` in packages/envoy/internal/dispatch/pmdoc/render.go). Upstream also chooses
 * angle brackets for some text that CommonMark rejects as an autolink, such as an email domain
 * label that starts with `-`; such a link is bracketed too. While upstream's handler writes or
 * peeks such a link, `resourceLink` is set, so it brackets the link.
 * This depends on `autolink` being the construct upstream's handler enters last before it writes
 * an autolink's text, so that `autolink` is the top of the stack while that text is written; the
 * rows of src/tests/autolink-backslash.test.ts hold it to that. A release whose handler enters
 * another construct after `autolink` and before the text, or enters no `autolink`, leaves that
 * text to the writer's own `text` handler, which doubles a backslash before `>`, and those rows
 * fail.
 * An email link whose next text opens with an email of its own is written as its bare address.
 * GFM's literal transform searches each text once over its decoded characters, so in angle
 * brackets the link ends the text before it, and the text after it, searched alone, links the
 * address it opens with (`<a@b.cc>.@y.zz`). Bare, the link's address and that text are one text,
 * whose search links the address and goes on past it, where the next `@` stands after a letter
 * and opens no email (`a@b.cc.@y.zz`). It is written so only where a search finds the address
 * from its first character: at the text's start, or after a character other than a letter, a
 * digit, `_` or `/`.
 * Writer only: a parse runs no handler.
 * `./lib` and `./lib-headless` spread `autolinkHandlers`, which holds the `link` handler, in their
 * markdown writer's `handlers`.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

/** CommonMark's email autolink and URI autolink forms: micromark's `autolink` construct reads
 *  nothing else between `<` and `>` as a link. */
const EMAIL_AUTOLINK =
  /^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$/;
const URI_AUTOLINK = /^[A-Za-z][A-Za-z0-9+.-]{1,31}:[!-;=?-~\u0080-\uffff]*$/;

/** An email GFM's literal transform links where a text opens with it. */
const EMAIL_AT_START = /^[\w+.-]+@[\w-]+(?:\.[\w-]+)+/;

/** Whether `node`, an email link, is written as its bare address (above): its next sibling is a
 *  text that opens with an email, and a search of the text it joins finds its address at its
 *  first character. */
function bareEmail(node: Link, parent: Parent | undefined): boolean {
  const child = node.children[0];
  if (parent === undefined || node.title || node.children.length !== 1 || child?.type !== "text")
    return false;
  if (`mailto:${child.value}` !== node.url || !EMAIL_AUTOLINK.test(child.value)) return false;
  const siblings = parent.children as readonly { type: string; value?: string }[];
  const index = siblings.indexOf(node);
  const next = siblings[index + 1];
  if (next?.type !== "text" || !EMAIL_AT_START.test(next.value ?? "")) return false;
  const prior = siblings[index - 1];
  return prior === undefined || (prior.type === "text" && !/[\w/]$/.test(prior.value ?? ""));
}

/** Whether upstream would write `node` in angle brackets that the reader reads as no link
 *  (`formatLinkAsAutolink`'s choice, against the forms the reader takes). */
function rejectedAutolink(node: Link): boolean {
  const child = node.children[0];
  if (node.title || node.children.length !== 1 || child?.type !== "text") return false;
  if (`mailto:${child.value}` === node.url) return !EMAIL_AUTOLINK.test(child.value);
  return (
    child.value === node.url && /^[a-z][a-z+.-]+:/i.test(node.url) && !URI_AUTOLINK.test(node.url)
  );
}

/** `write`'s answer, with `resourceLink` set while it runs where `node` is a link in a table cell
 *  whose address holds `|`, or one whose angle form the reader reads as no link, so that
 *  upstream's handler writes it in the bracketed form. */
function bracketingPipes(node: Link, state: State, write: () => string): string {
  if (!(state.stack.includes("tableCell") && node.url.includes("|")) && !rejectedAutolink(node)) {
    return write();
  }
  const resourceLink = state.options.resourceLink;
  state.options.resourceLink = true;
  try {
    return write();
  } finally {
    state.options.resourceLink = resourceLink;
  }
}

/** remark-stringify `link` handler: upstream's (`bracketingPipes`). */
function linkHandler(node: Link, parent: Parent | undefined, state: State, info: Info): string {
  const handlers = state.handlers;
  const ownText = handlers.text;
  handlers.text = (text: Text, textParent: Parent | undefined, textState: State, textInfo: Info) =>
    textState.stack.at(-1) === "autolink"
      ? text.value
      : ownText(text, textParent, textState, textInfo);
  try {
    const child = node.children[0];
    if (bareEmail(node, parent) && child?.type === "text") return ownText(child, node, state, info);
    return bracketingPipes(node, state, () => defaultHandlers.link(node, parent, state, info));
  } finally {
    handlers.text = ownText;
  }
}

/** The first character `linkHandler` writes for `node`: a bare email's first character, else
 *  upstream's peek (`bracketingPipes`). The text before a link is escaped by it: a `!` before `[`
 *  would open an image, and before `<` opens nothing. */
function linkPeek(node: Link, parent: Parent | undefined, state: State): string {
  const child = node.children[0];
  if (bareEmail(node, parent) && child?.type === "text") return child.value.charAt(0);
  return bracketingPipes(node, state, () => defaultHandlers.link.peek(node, parent, state));
}
linkHandler.peek = linkPeek;

/** The `link` handler of a markdown writer. */
export const autolinkHandlers = {
  link: linkHandler,
};
