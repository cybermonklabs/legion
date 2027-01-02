import type { Handle } from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";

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

function spell(leaf: Leaf | undefined, edge: "first" | "last", character: string) {
  if (leaf === undefined || !hasReference(character)) return;
  leaf[edge] = true;
  if (character === leaf.node.value) leaf.first = leaf.last = true;
}

function spellBoundary(left: Leaf | undefined, right: Leaf | undefined) {
  const before = lastCharacter(textOf(left));
  const after = firstCharacter(textOf(right));
  const ends = hasRunThatEnds(left, right);
  const starts = hasRunThatEnds(right, left);
  if (ends && isSpace(before)) spell(left, "last", before);
  if (starts && isSpace(after)) spell(right, "first", after);
  if (ends && left?.last && isLetter(after)) spell(right, "first", after);
  if (starts && right?.first && isLetter(before)) spell(left, "last", before);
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

export function spellMarkEdges(parent: TreeNode): void {
  if (parent.children === undefined) return;
  const leaves: Leaf[] = [];
  collectLeaves(parent.children, [], leaves);
  for (let index = 0; index <= leaves.length; index++)
    spellBoundary(leaves[index - 1], leaves[index]);
  for (let index = leaves.length; index >= 0; index--)
    spellBoundary(leaves[index - 1], leaves[index]);

  const spelled = new Map<TreeNode, TreeNode[]>();
  const changed = new Set<TreeNode>();
  for (const leaf of leaves) {
    const endsLink =
      parent.type === "link" && leaf === leaves.at(-1) && isSpace(textOf(leaf).slice(-1));
    if (leaf.first || leaf.last || endsLink) {
      spelled.set(leaf.node, pieces(leaf));
      changed.add(leaf.runs.at(-1) ?? parent);
    } else spellMarkEdges(leaf.node);
  }
  for (const node of changed)
    node.children = node.children?.flatMap((child) => spelled.get(child) ?? [child]);
}

const referenceHandler: Handle = (node: TreeNode) => `&#${String(node.value).codePointAt(0)};`;

export const characterReferenceHandler = Object.assign(referenceHandler, { peek: () => "&" });
