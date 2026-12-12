/**
 * The characters of a text, escaped as mdast-util-to-markdown's text handler escapes them, but for
 * an `@` inside a bare `dispatch://` address, which is written as itself.
 *
 * mdast-util-gfm-autolink-literal's unsafe pattern escapes an `@` between characters that could
 * make an email, so `dispatch://person/john.doe@example.com` would be written
 * `dispatch://person/john.doe\@example.com`. The reader keeps every bare `dispatch://` address
 * whole (./whole-addresses.ts), so no email starts at such an `@` and the escape changes no
 * reading. But the server reads addresses from the stored Markdown's characters
 * (`text.DispatchSpans`, `@legion/contracts`' `referenceSpans`), where that escape changes the
 * address it reads. The address spans are those `referenceSpans` gives, the rule both the reader
 * and the server take.
 *
 * Writer only: each address that holds an `@` is escaped apart from the text around it, with the
 * characters on either side as its context, so every other character is escaped as the whole
 * text's escaping would escape it.
 */
import { referenceSpans } from "@legion/contracts";
import { defaultHandlers, type Info, type State } from "mdast-util-to-markdown";

type TextNode = Parameters<typeof defaultHandlers.text>[0];
type Parent = Parameters<typeof defaultHandlers.text>[1];

/** The last code point of `value`, or "" for an empty one. */
function lastCharacter(value: string): string {
  const last = value.charCodeAt(value.length - 1);
  const previous = value.charCodeAt(value.length - 2);
  const pair = last >= 0xdc00 && last <= 0xdfff && previous >= 0xd800 && previous <= 0xdbff;
  return value.slice(pair ? -2 : -1);
}

/** The first code point of `value`, or "" for an empty one. */
function firstCharacter(value: string): string {
  const first = value.codePointAt(0);
  return first === undefined ? "" : String.fromCodePoint(first);
}

export function addressSafeText(node: TextNode, parent: Parent, state: State, info: Info): string {
  const value = node.value;
  const addresses =
    value.includes("@") && value.includes("dispatch://")
      ? referenceSpans(value, "dispatch://").filter((span) =>
          value.slice(span.start, span.end).includes("@")
        )
      : [];
  if (addresses.length === 0) return defaultHandlers.text(node, parent, state, info);
  const unsafe = state.unsafe;
  const withoutAt = unsafe.filter((pattern) => pattern.character !== "@");
  let written = "";
  let at = 0;
  const write = (end: number, inAddress: boolean): void => {
    if (end <= at) return;
    const before = at === 0 ? info.before : lastCharacter(value.slice(0, at));
    const after = end === value.length ? info.after : firstCharacter(value.slice(end));
    state.unsafe = inAddress ? withoutAt : unsafe;
    try {
      written += state.safe(value.slice(at, end), { ...info, before, after });
    } finally {
      state.unsafe = unsafe;
    }
    at = end;
  };
  for (const address of addresses) {
    write(address.start, false);
    write(address.end, true);
  }
  write(value.length, false);
  return written;
}
