import type { Handle } from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
import { hardBreakHandlers } from "./hard-break-before-html.js";

interface TreeNode {
  type: string;
  value?: unknown;
  children?: TreeNode[];
}

interface Leaf {
  readonly node: TreeNode;
  readonly runs: readonly TreeNode[];
  first: boolean;
  last: boolean;
}

const DELIMITED_BY_RUNS: ReadonlySet<string> = new Set(["strong", "emphasis", "delete"]);
const READ_AS_REPLACED = /[\p{Cc}\p{Cs}\p{Noncharacter_Code_Point}]/u;

const firstCharacter = (text: string) => /^./su.exec(text)?.[0] ?? "";
const lastCharacter = (text: string) => /.$/su.exec(text)?.[0] ?? "";

const isSpace = (character: string) => unicodeWhitespace(character.charCodeAt(0));
const isLetter = (character: string) =>
  character !== "" && !isSpace(character) && !unicodePunctuation(character.charCodeAt(0));
const hasReference = (character: string) =>
  "\t\n\f\r".includes(character) || !READ_AS_REPLACED.test(character);

const textOf = (leaf: Leaf | undefined) =>
  leaf?.node.type === "text" && typeof leaf.node.value === "string" ? leaf.node.value : "";

function collectLeaves(children: readonly TreeNode[], runs: readonly TreeNode[], into: Leaf[]) {
  for (const node of children) {
    if (DELIMITED_BY_RUNS.has(node.type)) collectLeaves(node.children ?? [], [...runs, node], into);
    else if (node.type !== "text" || node.value !== "")
      into.push({ node, runs, first: false, last: false });
  }
}

const hasRunThatEnds = (leaf: Leaf | undefined, neighbour: Leaf | undefined) => {
  const innermost = leaf?.runs.at(-1);
  return innermost !== undefined && !neighbour?.runs.includes(innermost);
};

function markEdges(left: Leaf | undefined, right: Leaf | undefined) {
  const before = lastCharacter(textOf(left));
  const after = firstCharacter(textOf(right));
  const spaceEnds = hasRunThatEnds(left, right) && isSpace(before);
  const spaceStarts = hasRunThatEnds(right, left) && isSpace(after);
  if (left && hasReference(before)) left.last ||= spaceEnds || (spaceStarts && isLetter(before));
  if (right && hasReference(after)) right.first ||= spaceStarts || (spaceEnds && isLetter(after));
}

const reference = (value: string): TreeNode => ({ type: "characterReference", value });

function pieces({ node, first, last }: Leaf): TreeNode[] {
  const text = String(node.value);
  const start = first ? firstCharacter(text) : "";
  const rest = text.slice(start.length);
  const end = last ? lastCharacter(rest) : "";
  const middle = rest.slice(0, rest.length - end.length);
  const words = middle.trimEnd();
  return [
    ...(start ? [reference(start)] : []),
    ...[words, middle.slice(words.length)].filter(Boolean).map((value) => ({ ...node, value })),
    ...(end ? [reference(end)] : []),
  ];
}

function spellEdges(parent: TreeNode): TreeNode {
  if (parent.children === undefined) return parent;
  const leaves: Leaf[] = [];
  collectLeaves(parent.children, [], leaves);
  for (let index = 0; index <= leaves.length; index++) markEdges(leaves[index - 1], leaves[index]);

  const spelled = new Map<TreeNode, TreeNode[]>();
  for (const leaf of leaves) {
    const endsLink = parent.type === "link" && leaf === leaves.at(-1) && textOf(leaf) !== "";
    if (leaf.first || leaf.last || endsLink) spelled.set(leaf.node, pieces(leaf));
  }
  const rebuild = (node: TreeNode): TreeNode[] => {
    const replaced = spelled.get(node);
    if (replaced !== undefined) return replaced;
    if (!DELIMITED_BY_RUNS.has(node.type)) return [spellEdges(node)];
    return [{ ...node, children: node.children?.flatMap(rebuild) }];
  };
  return { ...parent, children: parent.children.flatMap(rebuild) };
}

const rootHandler: Handle = (node, parent, state, info) =>
  hardBreakHandlers.root(spellEdges(node), parent, state, info);

const referenceHandler: Handle = (node: TreeNode) =>
  `&#${String(node.value).codePointAt(0)};`;

export const markEdgeSpaceHandlers = {
  root: rootHandler,
  characterReference: Object.assign(referenceHandler, { peek: () => "&" }),
};
