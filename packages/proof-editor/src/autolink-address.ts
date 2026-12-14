/**
 * CommonMark reads no escapes inside an angle autolink, so its address bypasses the text
 * handler. A table pipe needs the bracketed form instead: bare it ends the cell, and escaped
 * inside angle brackets the backslash becomes part of the address.
 *
 * An angle email splits the plain text GFM searches for literal addresses. That split can add
 * a link to either neighbouring text. The engine's syntax reader decides whether the bare
 * spelling instead keeps exactly the email and the plain text on each side.
 */

import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { indexIn } from "./hard-break-before-html.js";

// mdast's node types as the handlers take them; this package does not depend on @types/mdast.
type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];
type ReadSyntax = (source: string) => Parameters<typeof defaultHandlers.root>[0];

export type WriterCaller = "browser" | "server";

const linkUnsafe = new WeakMap<State["unsafe"], State["unsafe"]>();

function serverLinkSafe(state: State, safe: State["safe"]): State["safe"] {
  return (value, config) => {
    if (
      state.stack.includes("image") ||
      (!state.stack.includes("label") &&
        !state.stack.includes("destinationLiteral") &&
        !state.stack.includes("destinationRaw"))
    ) {
      return safe.call(state, value, config);
    }
    const unsafe = state.unsafe;
    let kept = linkUnsafe.get(unsafe);
    if (kept === undefined) {
      // The container-only grammar reads no inline directive in a link's label or destination.
      kept = unsafe.filter(
        (pattern) =>
          !(
            pattern.character === ":" &&
            pattern.before === "[^:]" &&
            pattern.after === "[A-Za-z]" &&
            pattern.inConstruct?.includes("phrasing")
          )
      );
      linkUnsafe.set(unsafe, kept);
    }
    state.unsafe = kept;
    try {
      return safe.call(state, value, config);
    } finally {
      state.unsafe = unsafe;
    }
  };
}

/** CommonMark's email autolink and URI autolink forms: micromark's `autolink` construct reads
 *  nothing else between `<` and `>` as a link. */
const EMAIL_AUTOLINK =
  /^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$/;
const URI_AUTOLINK = /^[A-Za-z][A-Za-z0-9+.-]{1,31}:[!-;=?-~\u0080-\uffff]*$/;

/** An email GFM's literal transform links where a text opens with it. */
const EMAIL_AT_START = /^[\w+.-]+@[\w-]+(?:\.[\w-]+)+/;
const ASCII_PUNCTUATION = /[!-/:-@[-`{-~]/g;

const bareSpellings = Symbol("bare email spellings");
type EmailState = State & { [bareSpellings]?: Map<string, boolean> };

function bareEmail(
  readSyntax: ReadSyntax,
  node: Link,
  parent: Parent | undefined,
  state: State
): boolean {
  const child = node.children[0];
  if (parent === undefined || node.title || node.children.length !== 1 || child?.type !== "text")
    return false;
  if (`mailto:${child.value}` !== node.url || !EMAIL_AUTOLINK.test(child.value)) return false;
  const siblings = parent.children as readonly { type: string; value?: string }[];
  const index = indexIn(parent, node, state);
  const prior = siblings[index - 1];
  const next = siblings[index + 1];
  if (prior !== undefined && prior.type !== "text") return false;
  if (next !== undefined && next.type !== "text") return false;
  const before = prior?.value ?? "";
  const after = next?.value ?? "";
  if (EMAIL_AT_START.test(after) && (prior === undefined || !/[\w/]$/.test(before))) return true;
  // A writer state belongs to one write. Its memo holds no entry past that write, while the
  // link's peek and handler, and repeated copies with the same neighbours, share its answer.
  let answers = (state as EmailState)[bareSpellings];
  if (answers === undefined) {
    answers = new Map();
    (state as EmailState)[bareSpellings] = answers;
  }
  const key = JSON.stringify([before, child.value, after]);
  const known = answers.get(key);
  if (known !== undefined) return known;
  const readsAsLink = (address: string, escaped: boolean): boolean => {
    const left = escaped ? before.replace(ASCII_PUNCTUATION, "\\$&") : before;
    const right = escaped ? after.replace(ASCII_PUNCTUATION, "\\$&") : after;
    const [paragraph, ...rest] = readSyntax(left + address + right).children;
    if (rest.length !== 0 || paragraph?.type !== "paragraph") return false;
    const children = paragraph.children;
    const first = children[0];
    const link = children[before === "" ? 0 : 1];
    const last = children.at(-1);
    return (
      children.length === 1 + Number(before !== "") + Number(after !== "") &&
      (before === "" || (first?.type === "text" && first.value === before)) &&
      link?.type === "link" &&
      link.url === node.url &&
      link.children.length === 1 &&
      link.children[0]?.type === "text" &&
      link.children[0].value === child.value &&
      (after === "" || (last?.type === "text" && last.value === after))
    );
  };
  // The writer escapes only some neighbouring punctuation; require the bare spelling to read
  // back with neighbours both raw and fully escaped before replacing a valid angle spelling.
  const bare =
    !readsAsLink(`<${child.value}>`, false) &&
    readsAsLink(child.value, false) &&
    readsAsLink(child.value, true);
  answers.set(key, bare);
  return bare;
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

export function autolinkHandlers(readSyntax: ReadSyntax, caller: () => WriterCaller) {
  const linkHandler = (
    node: Link,
    parent: Parent | undefined,
    state: State,
    info: Info
  ): string => {
    const handlers = state.handlers;
    const ownText = handlers.text;
    const safe = state.safe;
    if (caller() === "server") state.safe = serverLinkSafe(state, safe);
    handlers.text = (
      text: Text,
      textParent: Parent | undefined,
      textState: State,
      textInfo: Info
    ) =>
      textState.stack.at(-1) === "autolink"
        ? text.value
        : ownText(text, textParent, textState, textInfo);
    try {
      const child = node.children[0];
      if (bareEmail(readSyntax, node, parent, state) && child?.type === "text")
        return ownText(child, node, state, info);
      return bracketingPipes(node, state, () => defaultHandlers.link(node, parent, state, info));
    } finally {
      handlers.text = ownText;
      state.safe = safe;
    }
  };
  linkHandler.peek = (node: Link, parent: Parent | undefined, state: State): string => {
    const child = node.children[0];
    if (bareEmail(readSyntax, node, parent, state) && child?.type === "text")
      return child.value.charAt(0);
    return bracketingPipes(node, state, () => defaultHandlers.link.peek(node, parent, state));
  };
  return { link: linkHandler };
}
