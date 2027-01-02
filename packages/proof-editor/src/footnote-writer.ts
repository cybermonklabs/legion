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

function writtenName(node: Definition | Reference, state: State): string {
  const name = state.associationId(node);
  const { stack } = state;
  state.stack = ["label"];
  const written = state
    .safe(name, { before: OPENING, after: "]" })
    .replace(/&(?:#\w+|\w+);/g, (code) =>
      state.associationId({ identifier: code }) === code ? code : `\\${code}`
    )
    .replaceAll("|", "\\|");
  state.stack = stack;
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
  if (node.children?.length) {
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
