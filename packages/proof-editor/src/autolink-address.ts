import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

const HOST_LABEL = "[a-z\\d](?:[a-z\\d-]{0,61}[a-z\\d])?";
const MAIL_AUTOLINK = new RegExp(
  `^[\\w.!#$%&'*+/=?^\`{|}~-]+@${HOST_LABEL}(?:\\.${HOST_LABEL})*$`,
  "i"
);
const AUTOLINK_SCHEME = /^[a-z][a-z\d+.-]{1,31}:/i;

function readsAsAutolink({ children: [shown], url }: Link): boolean {
  if (shown?.type !== "text") return false;
  return shown.value === url ? AUTOLINK_SCHEME.test(url) : MAIL_AUTOLINK.test(shown.value);
}

function bracketingUnreadable(node: Link, state: State, write: () => string): string {
  const splitsCell = state.stack.includes("tableCell") && node.url.includes("|");
  if (!splitsCell && readsAsAutolink(node)) return write();
  const resourceLink = state.options.resourceLink;
  state.options.resourceLink = true;
  try {
    return write();
  } finally {
    state.options.resourceLink = resourceLink;
  }
}

function linkHandler(node: Link, parent: Parent | undefined, state: State, info: Info): string {
  const handlers = state.handlers;
  const ownText = handlers.text;
  handlers.text = (text: Text, textParent: Parent | undefined, textState: State, textInfo: Info) =>
    textState.stack.at(-1) === "autolink"
      ? text.value
      : ownText(text, textParent, textState, textInfo);
  try {
    return bracketingUnreadable(node, state, () => defaultHandlers.link(node, parent, state, info));
  } finally {
    handlers.text = ownText;
  }
}

function linkPeek(node: Link, parent: Parent | undefined, state: State): string {
  return bracketingUnreadable(node, state, () => defaultHandlers.link.peek(node, parent, state));
}
linkHandler.peek = linkPeek;

export const autolinkHandlers = {
  link: linkHandler,
};
