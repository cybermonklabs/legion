import type { Handle, Info, State } from "mdast-util-to-markdown";
import { nonInterruptingSublistJoin, opensWithSecondBlock } from "./empty-list-paragraph.js";
import { engineReader } from "./engine-reader.js";
import { indexIn } from "./hard-break-before-html.js";
import { startsLine, withLiteralLines } from "./written-lines.js";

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

type Spelling = (name: string, state: State) => string;

interface Naming {
  readonly names: Set<string>;
  referred: boolean;
  referredInCell: boolean;
}

interface Spelled {
  readonly spell: Spelling;
  readonly inCell: boolean;
}

const spelledByName = new WeakMap<State, ReadonlyMap<string, Spelled>>();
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

export function withFootnoteListsOpened<Node extends Written>(
  node: Node,
  state: State,
  interrupts = false,
  onFootnoteLine = false
): Node {
  if (!("children" in node)) return node;
  const opens =
    (onFootnoteLine && CONTAINERS.has(node.type)) ||
    (interrupts && node.type === "footnoteDefinition");
  const children: readonly Child[] =
    opens && node.type === "listItem" && opensWithSecondBlock(node)
      ? node.children.slice(1)
      : node.children;
  return {
    ...node,
    children: children.map((child, index) =>
      index === 0
        ? withFootnoteListsOpened(child, state, interrupts, opens)
        : withFootnoteListsOpened(
            child,
            state,
            standsRightUnder(children[index - 1], child, node, state)
          )
    ),
  };
}

function safeName(name: string, constructs: State["stack"], state: State): string {
  const { stack } = state;
  state.stack = constructs;
  const written = state.safe(name, { before: OPENING, after: "]" });
  state.stack = stack;
  return written;
}

const spelledBesideWords: Spelling = (name, state) =>
  safeName(name, ["phrasing", "reference"], state);

const spelledAsLabel: Spelling = (name, state) =>
  safeName(name, ["label"], state).replace(/&(?:#\w+|\w+);/g, (code) =>
    state.associationId({ identifier: code }) === code ? code : `\\${code}`
  );

function spelledWithSameSignsEscaped(names: ReadonlySet<string>, state: State): Spelling {
  const escaped = new Set("\\");
  for (const name of names) {
    for (const spell of [spelledBesideWords, spelledAsLabel]) {
      for (const [, sign = ""] of spell(name, state).matchAll(/\\([!-/:-@[-`{-~])/g))
        escaped.add(sign);
    }
  }
  return (name) =>
    name.replace(/[!-/:-@[-`{-~]/g, (sign) => (escaped.has(sign) ? `\\${sign}` : sign));
}

function spellingOf({ names, referred }: Naming, state: State): Spelling {
  if (!referred) return spelledAsLabel;
  const findsEachName = (spell: Spelling) =>
    new Set([...names].map((name) => referringKey(spell(name, state)))).size === 1;
  return (
    [spelledBesideWords, spelledAsLabel].find(findsEachName) ??
    spelledWithSameSignsEscaped(names, state)
  );
}

export function noteFootnoteNames(root: Parent, state: State): void {
  const namings = new Map<string, Naming>();
  const visit = (node: Written, inCell: boolean): void => {
    if (node.type === "footnoteReference" || node.type === "footnoteDefinition") {
      const name = state.associationId(node);
      const key = referringKey(name);
      const naming = namings.get(key) ?? {
        names: new Set(),
        referred: false,
        referredInCell: false,
      };
      naming.names.add(name);
      if (node.type === "footnoteReference") {
        naming.referred = true;
        naming.referredInCell ||= inCell;
      }
      namings.set(key, naming);
    }
    if (!("children" in node)) return;
    for (const child of node.children) visit(child, inCell || node.type === "tableCell");
  };
  visit(root, false);
  spelledByName.set(
    state,
    new Map(
      [...namings].map(([key, naming]) => [
        key,
        { spell: spellingOf(naming, state), inCell: naming.referredInCell },
      ])
    )
  );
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

function holdsFootnoteAloneInSpacedItem(node: Written): boolean {
  return definitionsIn(node).some(([, parent]) => isAloneInSpacedItem(parent));
}

export function noteFootnotesThatSpaceItems<Root extends Parent>(
  root: Root,
  written: (part: Root) => string
): void {
  for (const block of root.children) {
    if (!holdsFootnoteAloneInSpacedItem(block)) continue;
    const tried =
      block.type === "list"
        ? { ...block, children: block.children.filter(holdsFootnoteAloneInSpacedItem) }
        : block;
    const part: Root = { ...root, children: [tried] };
    const definitions = definitionsIn(part);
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

function spelledIn(state: State, name: string): Spelled {
  const spelled = spelledByName.get(state)?.get(referringKey(name));
  if (spelled === undefined) {
    throw new Error("The root handler noted no references: wrap it in preparedRoot");
  }
  return spelled;
}

function opensEscape(text: string, at: number): boolean {
  let slashes = 0;
  while (text[at - 1 - slashes] === "\\") slashes++;
  return slashes % 2 === 1;
}

function writtenName(node: Definition | Reference, state: State): string {
  const name = state.associationId(node);
  const { spell, inCell } = spelledIn(state, name);
  let written = spell(name, state);
  if (inCell) {
    written = written.replace(/\|/g, (bar, at: number) => (opensEscape(written, at) ? bar : "\\|"));
  }
  return written.replace(
    /[\t\n\r ]/g,
    (blank, at: number) => `${opensEscape(written, at) ? "\\" : ""}&#${blank.charCodeAt(0)};`
  );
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
    const body = state.indentLines(state.containerFlow(node, tracker.current()), (line, index) =>
      index === 0 || /^[\t ]*$/.test(line) ? line : `${INDENT}${line}`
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
  const following = { ...parent, children: next } as Parent;
  const { written } = withLiteralLines(state, () =>
    state.containerPhrasing(following, { ...info, before: "]", after: "\n" })
  );
  return written.startsWith(":");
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
