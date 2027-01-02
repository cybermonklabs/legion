import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

const MAIL_ADDRESS =
  /^mailto:[\w.!#$%&'*+/=?^`{|}~-]+@[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?(?:\.[a-z\d](?:[a-z\d-]{0,61}[a-z\d])?)*$/i;

function standsInAngleBrackets({ url, children }: Link, state: State): boolean {
  if (state.stack.includes("tableCell") && url.includes("|")) return false;
  const [words] = children;
  return !(words?.type === "text" && url === `mailto:${words.value}`) || MAIL_ADDRESS.test(url);
}

function withItsAddress(node: Link, state: State, write: () => string): string {
  if (standsInAngleBrackets(node, state)) return write();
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
    return withItsAddress(node, state, () => defaultHandlers.link(node, parent, state, info));
  } finally {
    handlers.text = ownText;
  }
}

function linkPeek(node: Link, parent: Parent | undefined, state: State): string {
  return withItsAddress(node, state, () => defaultHandlers.link.peek(node, parent, state));
}
linkHandler.peek = linkPeek;

export const autolinkHandlers = {
  link: linkHandler,
};
