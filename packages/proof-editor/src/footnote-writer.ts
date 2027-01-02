import type { Handle, Info, State } from "mdast-util-to-markdown";
import { indexIn } from "./hard-break-before-html.js";
import { noteCheckbox, startsLine } from "./written-lines.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Definition = Extract<Parent["children"][number], { type: "footnoteDefinition" }>;
type Reference = Extract<Parent["children"][number], { type: "footnoteReference" }>;
type Written = Parent | Parent["children"][number];

const OPENING = "[^";
const INDENT = "    ";
const CONTAINERS: ReadonlySet<string> = new Set([
  "blockquote",
  "footnoteDefinition",
  "list",
  "listItem",
]);

const referredInCell = new WeakMap<State, Map<string, boolean>>();

function referringKey(name: string): string {
  return name.toLowerCase().toUpperCase();
}

export function noteFootnoteReferences(root: Parent, state: State): void {
  const referred = new Map<string, boolean>();
  const visit = (node: Written, inCell: boolean): void => {
    if (node.type === "footnoteReference") {
      const key = referringKey(state.associationId(node));
      referred.set(key, inCell || referred.get(key) === true);
    } else if ("children" in node) {
      noteCheckbox(node);
      for (const child of node.children) visit(child, inCell || node.type === "tableCell");
    }
  };
  visit(root, false);
  referredInCell.set(state, referred);
}

function opensEscape(text: string, at: number): boolean {
  let slashes = 0;
  while (text[at - 1 - slashes] === "\\") slashes++;
  return slashes % 2 === 1;
}

function writtenName(node: Definition | Reference, state: State): string {
  const name = state.associationId(node);
  const inCell = referredInCell.get(state)?.get(referringKey(name));
  const unreferred = node.type === "footnoteDefinition" && inCell === undefined;
  const { stack } = state;
  state.stack = unreferred ? ["label"] : ["phrasing", "reference"];
  let written = state.safe(name, { before: OPENING, after: "]" });
  state.stack = stack;
  if (unreferred) {
    written = written.replace(/&(?:#\w+|\w+);/g, (code) =>
      state.associationId({ identifier: code }) === code ? code : `\\${code}`
    );
  }
  if (inCell) {
    written = written.replace(/\|/g, (bar, at: number) => (opensEscape(written, at) ? bar : "\\|"));
  }
  return written.replace(
    /[\t\n\r ]/g,
    (blank, at: number) => `${opensEscape(written, at) ? "\\" : ""}&#${blank.charCodeAt(0)};`
  );
}

function withFirstItemOpened<Block extends Written>(block: Block): Block {
  if (!("children" in block) || !CONTAINERS.has(block.type)) return block;
  const [first, ...rest] = block.children;
  if (first === undefined) return block;
  const [second] = rest;
  const opensOnALaterLine =
    block.type === "listItem" &&
    typeof block.checked !== "boolean" &&
    first.type === "paragraph" &&
    !first.children?.length &&
    second !== undefined &&
    second.type !== "paragraph";
  const children = opensOnALaterLine
    ? [withFirstItemOpened(second), ...rest.slice(1)]
    : [withFirstItemOpened(first), ...rest];
  return { ...block, children };
}

function interruptsParagraph(node: Definition, parent: Parent | undefined, state: State): boolean {
  if (parent?.type !== "listItem" || parent.spread) return false;
  const before = parent.children[indexIn(parent, node, state) - 1];
  return before?.type === "paragraph" && Boolean(before.children?.length);
}

function writesBlankLine({ children }: Definition): boolean {
  return Boolean(
    children?.some((child, index) =>
      child.type === "footnoteDefinition"
        ? writesBlankLine(child)
        : child.type !== "list" && index < children.length - 1
    )
  );
}

function spacesItemByItself(node: Definition, parent: Parent | undefined): boolean {
  return (
    parent?.type === "listItem" &&
    parent.spread === true &&
    parent.children.length === 1 &&
    !writesBlankLine(node)
  );
}

function definitionHandler(
  node: Definition,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const tracker = state.createTracker(info);
  const exit = state.enter("footnoteDefinition");
  let written = tracker.move(`${OPENING}${writtenName(node, state)}]:`);
  if (node.children?.length) {
    written += tracker.move(spacesItemByItself(node, parent) ? `\n${INDENT}` : " ");
    tracker.shift(INDENT.length);
    const body = state.containerFlow(
      interruptsParagraph(node, parent, state) ? withFirstItemOpened(node) : node,
      tracker.current()
    );
    written += tracker.move(
      state.indentLines(body, (line, index) =>
        index === 0 || /^[\t ]*$/.test(line) ? line : `${INDENT}${line}`
      )
    );
  }
  exit();
  return written;
}

function colonFollows(
  node: Reference,
  parent: Parent | undefined,
  state: State,
  info: Info
): boolean {
  if (parent === undefined || info.after !== ":") return false;
  const index = indexIn(parent, node, state);
  const next = parent.children
    .slice(index + 1, index + 3)
    .filter((child, position) => position === 0 || child.type !== "html");
  return state
    .containerPhrasing({ ...parent, children: next } as Parent, {
      ...info,
      before: "]",
      after: "\n",
    })
    .startsWith(":");
}

function referenceHandler(
  node: Reference,
  parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const readsAsDefinition = startsLine(node, info) && colonFollows(node, parent, state, info);
  return `${OPENING}${writtenName(node, state)}]${readsAsDefinition ? "\\" : ""}`;
}
referenceHandler.peek = () => "[";

export const footnoteHandlers = {
  footnoteDefinition: definitionHandler,
  footnoteReference: referenceHandler,
};
