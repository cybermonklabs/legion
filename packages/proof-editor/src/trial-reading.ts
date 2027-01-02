import type { defaultHandlers, Info, State } from "mdast-util-to-markdown";
import { engineReader } from "./engine-reader.js";

interface TreeNode {
  readonly type: string;
  readonly value?: unknown;
  readonly depth?: number;
  readonly checked?: boolean | null;
  readonly url?: string;
  readonly title?: string | null;
  readonly alt?: string | null;
  readonly label?: string | null;
  readonly data?: unknown;
  readonly children?: readonly TreeNode[];
}

type Root = Parameters<typeof defaultHandlers.root>[0];

const HOLDS_NO_BLOCK = new Set(["paragraph", "heading", "table"]);

function footnoteDefinitions(node: TreeNode): TreeNode[] {
  if (HOLDS_NO_BLOCK.has(node.type)) return [];
  const within = (node.children ?? []).flatMap(footnoteDefinitions);
  return node.type === "footnoteDefinition" ? [node, ...within] : within;
}

interface Footnote {
  readonly name: string;
  readonly definition: string;
}

const footnotesOfDocument = new WeakMap<State, readonly Footnote[]>();

function folded(name: string): string {
  return name.toLowerCase().toUpperCase();
}

export function noteFootnotes(document: Root, state: State, info: Info): void {
  const footnotes = footnoteDefinitions(document).map((definition) => ({
    name: folded(
      state.handle({ ...definition, type: "footnoteReference" }, undefined, state, info)
    ),
    definition: state.handle({ ...definition, children: [] }, undefined, state, info),
  }));
  footnotesOfDocument.set(state, footnotes);
}

export function footnotesOf(state: State): readonly Footnote[] {
  const footnotes = footnotesOfDocument.get(state);
  if (footnotes === undefined) {
    throw new Error("The root handler noted no footnotes: wrap it in preparedRoot");
  }
  return footnotes;
}

function definitionsNamedIn(written: string, footnotes: readonly Footnote[]): string[] {
  if (!written.includes("[^")) return [];
  const text = folded(written);
  const named = footnotes.filter(({ name }) => text.includes(name));
  return [...new Set(named.map(({ definition }) => definition))];
}

function inItsBlock(written: string, node: TreeNode, parent: TreeNode | undefined): string {
  if (parent?.type === "tableCell") return `| ${written} |\n| - |`;
  if (parent?.type !== "listItem" || parent.children?.[0] !== node) return written;
  const item = `* ${written.replaceAll("\n", "\n  ")}`;
  if (node.type !== "paragraph" || typeof parent.checked !== "boolean") return item;
  return item.replace(/^\* {1,3}/, `$&[${parent.checked ? "x" : " "}] `);
}

export const readings = { count: 0, ms: 0 };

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
  footnotes: readonly Footnote[]
): readonly TreeNode[] {
  const block = behindAFilesStart(inItsBlock(written, node, parent));
  const text = [block, ...definitionsNamedIn(written, footnotes)].join("\n\n");
  const clock = (globalThis as { engineClock?: () => number }).engineClock ?? (() => 0);
  const began = clock();
  const tree = engineReader.runSync(engineReader.parse(text), text);
  readings.count += 1;
  readings.ms += clock() - began;
  return withoutPositions(tree as TreeNode).children ?? [];
}

export function asHeld(node: TreeNode, parent: TreeNode | undefined): TreeNode {
  if (parent?.type === "tableCell") {
    const cell = { type: "tableCell", children: node.children };
    return { type: "table", children: [{ type: "tableRow", children: [cell] }] };
  }
  if (parent?.type !== "listItem" || parent.children?.[0] !== node) return node;
  const checked = node.type === "paragraph" ? parent.checked : null;
  return { type: "list", children: [{ type: "listItem", checked, children: [node] }] };
}

interface LinkAround {
  readonly link?: string;
  readonly linkTitle?: string | null;
}

interface Run {
  readonly marks: string;
  readonly words: string;
}

const HOLDS_WORDS = new Set(["paragraph", "heading", "tableCell"]);

function linkMark(url: string | undefined, title: string | null | undefined): string {
  return JSON.stringify(["link", url, title ?? ""]);
}

function runsOf(nodes: readonly TreeNode[], marks: ReadonlySet<string>): Run[] {
  return nodes.flatMap((node): Run[] => {
    const { type, value, url, title, alt, label, children } = node;
    if (children !== undefined) {
      return runsOf(children, new Set(marks).add(type === "link" ? linkMark(url, title) : type));
    }
    const { link, linkTitle } = (node.data ?? {}) as LinkAround;
    const around = link === undefined ? marks : new Set(marks).add(linkMark(link, linkTitle));
    const words =
      type === "text"
        ? String(value).replaceAll("\n", " ")
        : `\0${JSON.stringify([type, value, url, title ?? "", alt, label])}\0`;
    return [{ marks: [...around].sort().join(), words }];
  });
}

function shapeOf(node: TreeNode): unknown {
  const { type, depth, checked, children = [] } = node;
  if (!HOLDS_WORDS.has(type)) return [type, checked ?? null, children.map(shapeOf)];
  const joined: Run[] = [];
  for (const run of runsOf(children, new Set())) {
    const last = joined.at(-1);
    if (last?.marks !== run.marks) joined.push(run);
    else joined[joined.length - 1] = { ...last, words: last.words + run.words };
  }
  return [type, depth ?? null, joined];
}

export function sameWords(read: TreeNode | undefined, held: TreeNode): boolean {
  return read !== undefined && JSON.stringify(shapeOf(read)) === JSON.stringify(shapeOf(held));
}
