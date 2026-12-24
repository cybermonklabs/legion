import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Link = Parameters<typeof defaultHandlers.link>[0];
type Text = Parameters<typeof defaultHandlers.text>[0];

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

function linkPeek(node: Link, parent: Parent | undefined, state: State): string {
  return bracketingPipes(node, state, () => defaultHandlers.link.peek(node, parent, state));
}
linkHandler.peek = linkPeek;

export const autolinkHandlers = {
  link: linkHandler,
};
