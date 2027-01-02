import type { Handle, Info, State } from "mdast-util-to-markdown";
import { nonInterruptingSublistJoin, opensWithSecondBlock } from "./empty-list-paragraph.js";
import { engineReader } from "./engine-reader.js";
import { indexIn } from "./hard-break-before-html.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Definition = Extract<Parent["children"][number], { type: "footnoteDefinition" }>;
type Reference = Extract<Parent["children"][number], { type: "footnoteReference" }>;
type Child = Parent["children"][number];
type Written = Parent | Child;

const OPENING = "[^";
const INDENT = "    ";
const CONTAINERS: ReadonlySet<string> = new Set([
  "blockquote",
  "footnoteDefinition",
  "list",
  "listItem",
]);

const referredInCell = new WeakMap<State, Map<string, boolean>>();
const afterCheckbox = new WeakSet<Written>();
const interruptsParagraph = new WeakSet<Written>();
const startsBelowItsName = new WeakSet<Definition>();

function referringKey(name: string): string {
  return name.toLowerCase().toUpperCase();
}

function standsRightUnder(above: Child, node: Child, parent: Parent, state: State): boolean {
  return (
    parent.type === "listItem" &&
    !parent.spread &&
    above.type === "paragraph" &&
    Boolean(above.children?.length) &&
    nonInterruptingSublistJoin(above, node, parent, state) !== 1
  );
}

export function noteFootnoteReferences(root: Parent, state: State): void {
  const referred = new Map<string, boolean>();
  const visit = (node: Written, inCell: boolean, interrupts: boolean): void => {
    if (interrupts) interruptsParagraph.add(node);
    if (node.type === "footnoteReference") {
      const key = referringKey(state.associationId(node));
      referred.set(key, inCell || referred.get(key) === true);
    } else if ("children" in node) {
      if (node.type === "listItem" && typeof node.checked === "boolean") {
        const [first] = node.children;
        const opening = first?.type === "paragraph" ? first.children?.[0] : undefined;
        if (opening !== undefined) afterCheckbox.add(opening);
      }
      let above: Child | undefined;
      for (const child of node.children) {
        visit(
          child,
          inCell || node.type === "tableCell",
          above === undefined ? interrupts : standsRightUnder(above, child, node, state)
        );
        above = child;
      }
    }
  };
  visit(root, false, false);
  referredInCell.set(state, referred);
}

type Placed = readonly [definition: Definition, parent: Written];

function definitionsIn(node: Written): Placed[] {
  if (!("children" in node)) return [];
  return node.children.flatMap((child) => [
    ...(child.type === "footnoteDefinition" ? [[child, node] as const] : []),
    ...definitionsIn(child),
  ]);
}

function isAloneInSpacedItem(parent: Written): boolean {
  return parent.type === "listItem" && parent.spread === true && parent.children.length === 1;
}

export function noteFootnotesThatSpaceItems<Root extends Parent>(
  root: Root,
  written: (part: Root) => string
): void {
  for (const block of root.children) {
    const part: Root = { ...root, children: [block] };
    const definitions = definitionsIn(part);
    if (!definitions.some(([, parent]) => isAloneInSpacedItem(parent))) continue;
    const read = definitionsIn(engineReader.parse(written(part)) as Parent);
    if (read.length !== definitions.length) continue;
    for (const [index, [definition, parent]] of definitions.entries()) {
      const [, item] = read[index];
      if (isAloneInSpacedItem(parent) && item.type === "listItem" && !item.spread) {
        startsBelowItsName.add(definition);
      }
    }
  }
}

function isReferredInCell(name: string, state: State): boolean | undefined {
  const referred = referredInCell.get(state);
  if (referred === undefined) {
    throw new Error("A footnote is written before noteFootnoteReferences read its document");
  }
  return referred.get(referringKey(name));
}

function opensEscape(text: string, at: number): boolean {
  let slashes = 0;
  while (text[at - 1 - slashes] === "\\") slashes++;
  return slashes % 2 === 1;
}

function writtenName(node: Definition | Reference, state: State): string {
  const name = state.associationId(node);
  const inCell = isReferredInCell(name, state);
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
  const [first, ...rest] =
    block.type === "listItem" && opensWithSecondBlock(block)
      ? block.children.slice(1)
      : block.children;
  return first === undefined
    ? block
    : { ...block, children: [withFirstItemOpened(first), ...rest] };
}

function definitionHandler(
  node: Definition,
  _parent: Parent | undefined,
  state: State,
  info: Info
): string {
  const tracker = state.createTracker(info);
  const exit = state.enter("footnoteDefinition");
  let written = tracker.move(`${OPENING}${writtenName(node, state)}]:`);
  if (node.children?.length) {
    tracker.shift(INDENT.length);
    const body = state.indentLines(
      state.containerFlow(
        interruptsParagraph.has(node) ? withFirstItemOpened(node) : node,
        tracker.current()
      ),
      (line, index) => (index === 0 || /^[\t ]*$/.test(line) ? line : `${INDENT}${line}`)
    );
    written += `${startsBelowItsName.has(node) ? `\n${INDENT}` : " "}${body}`;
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
  const readsAsDefinition =
    info.before === "\n" && !afterCheckbox.has(node) && colonFollows(node, parent, state, info);
  return `${OPENING}${writtenName(node, state)}]${readsAsDefinition ? "\\" : ""}`;
}
referenceHandler.peek = () => "[";

export const footnoteHandlers = {
  footnoteDefinition: definitionHandler,
  footnoteReference: referenceHandler,
};
