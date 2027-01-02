import type { Handle, Info, State } from "mdast-util-to-markdown";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Written = Parent | Parent["children"][number];

export const LINE_BREAK = /\r\n|\n|\r/;

const afterCheckbox = new WeakSet<Written>();

export function noteCheckbox(
  paragraph: Parent,
  parent: Parent | undefined,
  opening: Written | undefined
): void {
  if (parent?.type !== "listItem" || typeof parent.checked !== "boolean") return;
  if (parent.children[0] === paragraph && opening !== undefined) afterCheckbox.add(opening);
}

export function followsCheckbox(node: Written): boolean {
  return afterCheckbox.has(node);
}

export function startsLine(node: Written, info: Info): boolean {
  return info.before === "\n" && !followsCheckbox(node);
}

export function writesOneLine(state: State): boolean {
  return state.stack.includes("headingAtx") || state.stack.includes("tableCell");
}

export function breaksAsSpaces(text: string): string {
  return text.replace(new RegExp(LINE_BREAK, "g"), " ");
}

export type LiteralKind = "code" | "html";
const literalLines = new WeakMap<State, Map<number, LiteralKind>>();

export function withLiteralLines(
  state: State,
  write: () => string
): { written: string; kinds: ReadonlyMap<number, LiteralKind> } {
  const outer = literalLines.get(state);
  const kinds = new Map<number, LiteralKind>();
  literalLines.set(state, kinds);
  try {
    return { written: write(), kinds };
  } finally {
    if (outer === undefined) literalLines.delete(state);
    else literalLines.set(state, outer);
  }
}

export function noteLiteralLines(
  written: string,
  kind: LiteralKind,
  state: State,
  info: Info
): string {
  const [first, ...later] = written.split(LINE_BREAK);
  const opening = first === "" ? 1 : 0;
  for (let index = opening; index < later.length; index++) {
    literalLines.get(state)?.set(info.now.line + index + 1, kind);
  }
  return written;
}
