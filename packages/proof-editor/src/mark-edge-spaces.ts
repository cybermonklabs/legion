import type { Handle } from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
import { endsInAnEscape } from "./proof-mark-writer.js";

interface TreeNode {
  type: string;
  value?: unknown;
  children?: TreeNode[];
}

type Edge = "first" | "last";

interface Leaf {
  readonly node: TreeNode;
  readonly parent: TreeNode;
  readonly runs: readonly TreeNode[];
  first: boolean;
  last: boolean;
}

interface EdgedText extends TreeNode {
  readonly type: "edgedText";
  readonly value: string;
  readonly first: string;
  readonly last: string;
}

const DELIMITED_BY_RUNS: ReadonlySet<string> = new Set(["strong", "emphasis", "delete"]);
const CLOSING_SIGN = ")";
const READ_AS_REPLACED = /[\p{Cc}\p{Cs}\p{Noncharacter_Code_Point}]/u;
const CHARACTER_AT = { first: /^./su, last: /.$/su };
const SPACES_AT = { first: /^\s+/, last: /\s+$/ };

const characterAt = (text: string, edge: Edge) => CHARACTER_AT[edge].exec(text)?.[0] ?? "";
const childAt = (node: TreeNode, edge: Edge) => node.children?.at(edge === "first" ? 0 : -1);
const hasReference = (character: string) =>
  "\t\n\f\r".includes(character) || !READ_AS_REPLACED.test(character);
const isSymbolOfTwoUnits = (character: string) =>
  character.length === 2 && /[\p{P}\p{S}]/u.test(character);

function kindOf(character: string): "space" | "punctuation" | "letter" {
  const unit = character.charCodeAt(0);
  if (character === "" || unicodeWhitespace(unit)) return "space";
  return unicodePunctuation(unit) ? "punctuation" : "letter";
}

const wordsOf = ({ type, value }: TreeNode) =>
  type === "text" && typeof value === "string" ? value : "";

function holdsSpaceAt(node: TreeNode | undefined, edge: Edge): boolean {
  const child = node && childAt(node, edge);
  return child
    ? holdsSpaceAt(child, edge)
    : node !== undefined && SPACES_AT[edge].test(wordsOf(node));
}

function writtenAt(leaf: Leaf | undefined, edge: Edge): string {
  if (leaf === undefined) return "";
  if (leaf[edge]) return "&";
  if (leaf.node.type === "text") return characterAt(wordsOf(leaf.node), edge);
  return leaf.node.type === "break" && edge === "last" ? "\n" : CLOSING_SIGN;
}

function leavesOf(parent: TreeNode, inComment: boolean): Leaf[] {
  const leaves: Leaf[] = [];
  const collect = (within: TreeNode, runs: readonly TreeNode[]) => {
    for (const node of within.children ?? []) {
      if (DELIMITED_BY_RUNS.has(node.type)) collect(node, [...runs, node]);
      else if (inComment && node.type === "dispatchMark") collect(node, runs);
      else if (node.type !== "text" || node.value !== "")
        leaves.push({ node, parent: within, runs, first: false, last: false });
    }
  };
  collect(parent, []);
  return leaves;
}

const hasRunThatEnds = (leaf: Leaf | undefined, neighbour: Leaf | undefined) => {
  const innermost = leaf?.runs.at(-1);
  return innermost !== undefined && !neighbour?.runs.includes(innermost);
};

function spell(leaf: Leaf | undefined, edge: Edge): boolean {
  if (leaf?.node.type !== "text") return true;
  const character = characterAt(wordsOf(leaf.node), edge);
  if (!hasReference(character)) return false;
  leaf[edge] = true;
  if (character === leaf.node.value) leaf.first = leaf.last = true;
  return true;
}

function spellBoundary(left: Leaf | undefined, right: Leaf | undefined): boolean {
  const sides = [
    { inside: left, edge: "last", outside: right, across: "first" },
    { inside: right, edge: "first", outside: left, across: "last" },
  ] as const;
  const ending = sides.filter(({ inside, outside }) => hasRunThatEnds(inside, outside));
  let spelled = true;
  for (const { inside, edge } of ending)
    if (kindOf(writtenAt(inside, edge)) === "space") spelled = spell(inside, edge) && spelled;
  for (const { inside, edge, outside, across } of ending) {
    const beside = writtenAt(outside, across);
    if (kindOf(writtenAt(inside, edge)) !== "punctuation" || kindOf(beside) !== "letter") continue;
    const spelledInside = inside?.[edge] || holdsSpaceAt(inside?.node, edge);
    if (spelledInside || !isSymbolOfTwoUnits(beside)) spelled = spell(outside, across) && spelled;
  }
  return spelled;
}

function spellBoundaries(leaves: readonly Leaf[]): boolean {
  let spelled = true;
  for (let index = 0; index <= leaves.length; index++)
    spelled = spellBoundary(leaves[index - 1], leaves[index]) && spelled;
  for (let index = leaves.length; index >= 0; index--)
    spelled = spellBoundary(leaves[index - 1], leaves[index]) && spelled;
  return spelled;
}

function takeSpaces(node: TreeNode, edge: Edge): string {
  let taken = "";
  for (let child = childAt(node, edge); child?.type === "text"; child = childAt(node, edge)) {
    const words = wordsOf(child);
    const spaces = SPACES_AT[edge].exec(words)?.[0] ?? "";
    taken = edge === "first" ? taken + spaces : spaces + taken;
    child.value =
      edge === "first" ? words.slice(spaces.length) : words.slice(0, -spaces.length || undefined);
    if (child.value !== "") break;
    node.children?.splice(node.children.indexOf(child), 1);
  }
  return taken;
}

function withSpacesOutside(node: TreeNode): TreeNode[] {
  node.children = node.children?.flatMap(withSpacesOutside);
  if (!DELIMITED_BY_RUNS.has(node.type) && node.type !== "link") return [node];
  const spaces = (edge: Edge) => {
    const value = takeSpaces(node, edge);
    return value === "" ? [] : [{ type: "text", value }];
  };
  const before = spaces("first");
  const after = spaces("last");
  return [...before, ...(node.children?.length ? [node] : []), ...after];
}

function edged({ node, first, last }: Leaf): EdgedText {
  const words = wordsOf(node);
  const start = first ? characterAt(words, "first") : "";
  const rest = words.slice(start.length);
  const end = last ? characterAt(rest, "last") : "";
  return {
    type: "edgedText",
    value: rest.slice(0, rest.length - end.length),
    first: start,
    last: end,
  };
}

export function spellMarkEdges(parent: TreeNode, inComment = false): void {
  if (parent.children === undefined) return;
  let leaves = leavesOf(parent, inComment);
  if (!spellBoundaries(leaves)) {
    parent.children = parent.children.flatMap(withSpacesOutside);
    leaves = leavesOf(parent, inComment);
    spellBoundaries(leaves);
  }
  const spelled = new Map<TreeNode, TreeNode>();
  for (const leaf of leaves) {
    const escapedOnlyHere = parent.type === "link" && holdsSpaceAt(leaf.node, "last");
    if (leaf.node.type !== "text")
      spellMarkEdges(leaf.node, inComment || leaf.node.type === "proofMark");
    else if (leaf.first || leaf.last || escapedOnlyHere) spelled.set(leaf.node, edged(leaf));
  }
  for (const { parent: holder } of leaves)
    holder.children = holder.children?.map((child) => spelled.get(child) ?? child);
}

const reference = (character: string) => (character ? `&#${character.codePointAt(0)};` : "");

export const edgedTextHandler: Handle = ({ value, first, last }: EdgedText, _, state, info) => {
  const words = state.safe(value, {
    ...info,
    before: first || info.before,
    after: last || info.after,
  });
  const ended = last && endsInAnEscape(words) ? `${words}\\` : words;
  return reference(first) + ended + reference(last);
};
