import type { Handle, Info, State } from "mdast-util-to-markdown";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Written = Parent | Parent["children"][number];

export const LINE_BREAK = /\r\n|\n|\r/;

const afterCheckbox = new WeakSet<Written>();

export function noteCheckbox(node: Written): void {
  if (node.type !== "listItem" || typeof node.checked !== "boolean") return;
  const [first] = node.children;
  const opening = first?.type === "paragraph" ? first.children?.[0] : undefined;
  if (opening !== undefined) afterCheckbox.add(opening);
}

export function startsLine(node: Written, info: Info): boolean {
  return info.before === "\n" && !afterCheckbox.has(node);
}

export function writesOneLine(state: State): boolean {
  return state.stack.includes("headingAtx") || state.stack.includes("tableCell");
}

export function breaksAsSpaces(text: string): string {
  return text.replace(new RegExp(LINE_BREAK, "g"), " ");
}
