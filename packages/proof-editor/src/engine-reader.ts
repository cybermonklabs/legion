import type { defaultHandlers, Info, State } from "mdast-util-to-markdown";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { applyParseRemarkPlugins } from "./remark-plugins.js";

export const engineReader = applyParseRemarkPlugins(unified().use(remarkParse), {
  rawHtml: "refuse",
  softBreaks: "space",
  typedBlocks: { mode: "none" },
});

interface TreeNode {
  readonly type: string;
  readonly value?: unknown;
  readonly checked?: boolean | null;
  readonly children?: readonly TreeNode[];
}

type Root = Parameters<typeof defaultHandlers.root>[0];

const HOLDS_NO_BLOCK = new Set(["paragraph", "heading", "table"]);

function footnoteDefinitions(node: TreeNode): TreeNode[] {
  if (HOLDS_NO_BLOCK.has(node.type)) return [];
  const within = (node.children ?? []).flatMap(footnoteDefinitions);
  return node.type === "footnoteDefinition" ? [node, ...within] : within;
}

const definitionsOfDocument = new WeakMap<State, readonly string[]>();

export function noteFootnotes(document: Root, state: State, info: Info): void {
  const written = footnoteDefinitions(document).map((definition) =>
    state.handle({ ...definition, children: [] }, undefined, state, info)
  );
  definitionsOfDocument.set(state, [...new Set(written)]);
}

function folded(name: string): string {
  return name.toLowerCase().toUpperCase();
}

function namedFootnotes(written: string, state: State): string[] {
  if (!written.includes("[^")) return [];
  const text = folded(written);
  return (definitionsOfDocument.get(state) ?? []).filter((definition) =>
    text.includes(folded(definition.slice(0, -1)))
  );
}

function inItsBlock(written: string, node: TreeNode, parent: TreeNode | undefined): string {
  if (parent?.type === "tableCell") return `| ${written} |\n| - |`;
  if (parent?.type !== "listItem" || parent.children?.[0] !== node) return written;
  const item = `* ${written.replaceAll("\n", "\n  ")}`;
  if (node.type !== "paragraph" || typeof parent.checked !== "boolean") return item;
  return item.replace(/^\* {1,3}/, `$&[${parent.checked ? "x" : " "}] `);
}

const BYTE_ORDER_MARK = "\ufeff";

function behindAFilesStart(text: string): string {
  return text.startsWith(BYTE_ORDER_MARK) ? BYTE_ORDER_MARK + text : text;
}

function withoutPositions(node: TreeNode): TreeNode {
  const { position: _, children, ...own } = node as TreeNode & { position?: unknown };
  if (children === undefined) return own;
  const joined: TreeNode[] = [];
  for (const child of children.map(withoutPositions)) {
    const last = joined.at(-1);
    if (child.type === "text" && last?.type === "text") {
      joined[joined.length - 1] = { ...last, value: `${last.value}${child.value}` };
    } else {
      joined.push(child);
    }
  }
  return { ...own, children: joined };
}

export function readInPlace(
  written: string,
  node: TreeNode,
  parent: TreeNode | undefined,
  state: State
): string {
  const block = behindAFilesStart(inItsBlock(written, node, parent));
  const text = [block, ...namedFootnotes(written, state)].join("\n\n");
  const tree = engineReader.runSync(engineReader.parse(text), text);
  return JSON.stringify(withoutPositions(tree as TreeNode));
}
