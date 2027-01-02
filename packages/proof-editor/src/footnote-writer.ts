import type { Handle, Info, State } from "mdast-util-to-markdown";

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
      for (const child of node.children) visit(child, inCell || node.type === "tableCell");
    }
  };
  visit(root, false);
  referredInCell.set(state, referred);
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
      state.associationId({ type: "definition", identifier: code, url: "" }) === code
        ? code
        : `\\${code}`
    );
  }
  if (inCell) written = written.replaceAll("|", "\\|");
  return written.replace(
    /(\\*)([\t\n\r ])/g,
    (_, slashes: string, blank: string) =>
      `${slashes}${slashes.length % 2 === 1 ? "\\" : ""}&#${blank.charCodeAt(0)};`
  );
}

function endsInOpenParagraph(block: Written | undefined): boolean {
  if (block === undefined || !("children" in block)) return false;
  if (block.type === "paragraph") return block.children.length > 0;
  return CONTAINERS.has(block.type) && endsInOpenParagraph(block.children.at(-1));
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

function interruptsParagraph(node: Definition, parent: Parent | undefined): boolean {
  if (parent?.type !== "listItem" || parent.spread) return false;
  return endsInOpenParagraph(parent.children[parent.children.indexOf(node) - 1]);
}

function spacesItemByItself(node: Definition, parent: Parent | undefined): boolean {
  if (parent?.type !== "listItem" || !parent.spread || parent.children.length > 1) return false;
  return node.children
    .slice(0, -1)
    .every(({ type }) => type === "list" || type === "footnoteDefinition");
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
  if (node.children.length > 0) {
    written += tracker.move(spacesItemByItself(node, parent) ? `\n${INDENT}` : " ");
    tracker.shift(INDENT.length);
    const body = state.containerFlow(
      interruptsParagraph(node, parent) ? withFirstItemOpened(node) : node,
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

function referenceHandler(node: Reference, _parent: Parent | undefined, state: State): string {
  return `${OPENING}${writtenName(node, state)}]`;
}
referenceHandler.peek = () => "[";

export const footnoteHandlers = {
  footnoteDefinition: definitionHandler,
  footnoteReference: referenceHandler,
};
