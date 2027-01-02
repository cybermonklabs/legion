import type { Handle, Info, State } from "mdast-util-to-markdown";
import { unicodePunctuation, unicodeWhitespace } from "micromark-util-character";
import { endsInAnEscape } from "./proof-mark-writer.js";

interface TreeNode {
  type: string;
  marker?: string;
  depth?: number;
  value?: unknown;
  children?: TreeNode[];
}

type Edge = "first" | "last";

interface Run {
  readonly node: TreeNode;
  readonly parent: TreeNode;
  readonly sign: string;
}

interface Leaf {
  readonly node: TreeNode;
  readonly runs: readonly Run[];
  first: boolean;
  last: boolean;
}

interface Sign {
  readonly written: string;
  closes: boolean;
  opens: boolean;
}

interface EdgedText extends Readonly<Record<Edge, boolean>> {
  readonly meetsReference: boolean;
}

interface Writer {
  readonly signOf: (mark: TreeNode) => string;
  readonly spellsLettersBesideSigns: boolean;
  readonly edgedTexts: Map<TreeNode, EdgedText>;
}

const DELIMITED_BY_RUNS: ReadonlySet<string> = new Set(["strong", "emphasis", "delete"]);
const ATTENTION_SIGNS = "*_~";
const ANY_PUNCTUATION = ")";
const READ_AS_REPLACED = /[\p{Cc}\p{Cs}\p{Noncharacter_Code_Point}]/u;
const ADDRESS_START = /(^|[\s(*_[\]~])(www)\./gi;

function characterAt(text: string, edge: Edge): string {
  const found = edge === "first" ? /^./su.exec(text.slice(0, 2)) : /.$/su.exec(text.slice(-2));
  return found?.[0] ?? "";
}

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
  if (child) return holdsSpaceAt(child, edge);
  const character = node ? characterAt(wordsOf(node), edge) : "";
  return character !== "" && kindOf(character) === "space";
}

function writtenAt(leaf: Leaf | undefined, edge: Edge): string {
  if (leaf === undefined) return "";
  if (leaf[edge]) return "&";
  if (leaf.node.type !== "text")
    return leaf.node.type === "break" && edge === "last" ? "\n" : ANY_PUNCTUATION;
  const character = characterAt(wordsOf(leaf.node), edge);
  return edge === "first" && ATTENTION_SIGNS.includes(character) ? "\\" : character;
}

function joinMarksOfOneSign(parent: TreeNode, signOf: Writer["signOf"]): void {
  const joined: TreeNode[] = [];
  for (const node of parent.children ?? []) {
    const last = joined.at(-1);
    const isOneMark = DELIMITED_BY_RUNS.has(node.type) && last?.type === node.type;
    if (!isOneMark || signOf(last) !== signOf(node)) joined.push(node);
    else for (const child of node.children ?? []) last.children?.push(child);
  }
  parent.children = joined;
}

export const isWrittenOnOneLine = ({ type, depth = 0 }: Pick<TreeNode, "type" | "depth">) =>
  type === "tableCell" || (type === "heading" && depth >= 3);

function dropUnwrittenBreaks(parent: TreeNode, line: TreeNode): void {
  parent.children = parent.children?.filter(({ type }, index, siblings) => {
    if (type !== "break") return true;
    const before = siblings[index - 1];
    if (before === undefined) return parent !== line;
    return before.type !== "break" && !/[\t ]$/.test(wordsOf(before).slice(-1));
  });
}

function leavesOf(parent: TreeNode, { signOf }: Writer): Leaf[] {
  const leaves: Leaf[] = [];
  const isOneLine = isWrittenOnOneLine(parent);
  const collect = (within: TreeNode, runs: readonly Run[]) => {
    if (isOneLine) dropUnwrittenBreaks(within, parent);
    joinMarksOfOneSign(within, signOf);
    for (const node of within.children ?? []) {
      if (DELIMITED_BY_RUNS.has(node.type))
        collect(node, [...runs, { node, parent: within, sign: signOf(node) }]);
      else if (node.type !== "text" || node.value !== "")
        leaves.push({ node, runs, first: false, last: false });
    }
  };
  collect(parent, []);
  return leaves;
}

const runsEndingAt = (leaf: Leaf | undefined, beside: Leaf | undefined) =>
  leaf?.runs.filter((run) => !beside?.runs.includes(run)) ?? [];

function signsBetween(left: Leaf | undefined, right: Leaf | undefined): Sign[] {
  const signs: Sign[] = [];
  const add = (written: string, closes: boolean) => {
    const last = signs.at(-1);
    if (last?.written !== written) signs.push({ written, closes, opens: !closes });
    else if (closes) last.closes = true;
    else last.opens = true;
  };
  for (const run of runsEndingAt(left, right).reverse()) add(run.sign, true);
  for (const run of runsEndingAt(right, left)) add(run.sign, false);
  return signs;
}

const needsNoLetterAcross = ({ written }: Sign, inside: string) =>
  written === "_" || kindOf(inside) === "punctuation";

const readsBesideSigns = ({ written }: Sign, inside: string) =>
  written === "*" && ATTENTION_SIGNS.includes(inside);

function spell(leaf: Leaf | undefined, edge: Edge): boolean {
  if (leaf?.node.type !== "text") return true;
  const character = characterAt(wordsOf(leaf.node), edge);
  if (!hasReference(character)) return false;
  leaf[edge] = true;
  if (character === leaf.node.value) leaf.first = leaf.last = true;
  return true;
}

function spellLetter(
  writer: Writer,
  sign: Sign,
  next: Sign | undefined,
  [outside, across]: readonly [Leaf | undefined, Edge],
  [inside, edge]: readonly [Leaf | undefined, Edge]
): boolean {
  const letter = writtenAt(outside, across);
  if (kindOf(letter) !== "letter") return true;
  const besideReference = inside?.[edge] || holdsSpaceAt(inside?.node, edge);
  if (letter.length === 2 && besideReference) return spell(outside, across);
  const beside = next?.written ?? writtenAt(inside, edge);
  if (!needsNoLetterAcross(sign, beside) || isSymbolOfTwoUnits(letter)) return true;
  const isBetweenMarks = sign.closes && sign.opens;
  if (readsBesideSigns(sign, beside) && (isBetweenMarks || !writer.spellsLettersBesideSigns))
    return true;
  return spell(outside, across);
}

function spellBoundary(
  writer: Writer,
  left: Leaf | undefined,
  right: Leaf | undefined
): boolean {
  const signs = signsBetween(left, right);
  const first = signs.at(0);
  const last = signs.at(-1);
  if (first === undefined || last === undefined) return true;
  const isSpace = (leaf: Leaf | undefined, edge: Edge) => kindOf(writtenAt(leaf, edge)) === "space";
  let spelled = true;
  if (first.closes && isSpace(left, "last")) spelled = spell(left, "last");
  if (last.opens && isSpace(right, "first")) spelled = spell(right, "first") && spelled;
  if (first.opens)
    spelled = spellLetter(writer, first, signs.at(1), [left, "last"], [right, "first"]) && spelled;
  if (last.closes)
    spelled = spellLetter(writer, last, signs.at(-2), [right, "first"], [left, "last"]) && spelled;
  return spelled;
}

function boundariesNotSpelled(leaves: readonly Leaf[], writer: Writer): ReadonlySet<number> {
  const failed = new Set<number>();
  const visit = (index: number) => {
    if (!spellBoundary(writer, leaves[index - 1], leaves[index])) failed.add(index);
  };
  for (let index = 0; index <= leaves.length; index++) visit(index);
  for (let index = leaves.length; index >= 0; index--) visit(index);
  return failed;
}

const canGiveSpaces = ({ type }: TreeNode) => DELIMITED_BY_RUNS.has(type) || type === "link";
const isEmptied = (node: TreeNode) =>
  node.type === "text" ? node.value === "" : canGiveSpaces(node) && !node.children?.length;

function takeSpaces(node: TreeNode, edge: Edge): string {
  const first = edge === "first";
  if (node.type === "text") {
    const words = wordsOf(node);
    const kept = first ? words.trimStart() : words.trimEnd();
    node.value = kept;
    return first ? words.slice(0, words.length - kept.length) : words.slice(kept.length);
  }
  if (!canGiveSpaces(node) || node.children === undefined) return "";
  let taken = "";
  let emptied = 0;
  for (; emptied < node.children.length; emptied++) {
    const child = node.children[first ? emptied : node.children.length - 1 - emptied];
    const spaces = takeSpaces(child, edge);
    taken = first ? taken + spaces : spaces + taken;
    if (!isEmptied(child)) break;
  }
  node.children.splice(first ? 0 : node.children.length - emptied, emptied);
  return taken;
}

const textsOf = (value: string) => (value === "" ? [] : [{ type: "text", value }]);

function moveEverySpaceOut(parent: TreeNode): void {
  parent.children = parent.children?.flatMap((child) => {
    if (!canGiveSpaces(child)) return [child];
    const first = takeSpaces(child, "first");
    const last = takeSpaces(child, "last");
    moveEverySpaceOut(child);
    return [...textsOf(first), ...(isEmptied(child) ? [] : [child]), ...textsOf(last)];
  });
}

function moveSpacesOut(leaves: readonly Leaf[], boundaries: Iterable<number>): boolean {
  const marks: { readonly run: Run; readonly depth: number; readonly edge: Edge }[] = [];
  const add = (leaf: Leaf | undefined, beside: Leaf | undefined, edge: Edge) => {
    const [run] = runsEndingAt(leaf, beside);
    if (run !== undefined) marks.push({ run, depth: leaf?.runs.indexOf(run) ?? 0, edge });
  };
  for (const index of boundaries) {
    add(leaves[index - 1], leaves[index], "last");
    add(leaves[index], leaves[index - 1], "first");
  }
  marks.sort((one, other) => one.depth - other.depth);
  const spacesBeside = new Map<TreeNode, Record<Edge, string>>();
  const holders = new Set<TreeNode>();
  for (const { run, edge } of marks) {
    const value = takeSpaces(run.node, edge);
    if (value === "") continue;
    spacesBeside.set(run.node, {
      ...(spacesBeside.get(run.node) ?? { first: "", last: "" }),
      [edge]: value,
    });
    holders.add(run.parent);
  }
  for (const holder of holders)
    holder.children = holder.children?.flatMap((child) => {
      const spaces = spacesBeside.get(child);
      if (spaces === undefined) return [child];
      return [
        ...textsOf(spaces.first),
        ...(isEmptied(child) ? [] : [child]),
        ...textsOf(spaces.last),
      ];
    });
  return holders.size > 0;
}

function withoutAsks(nodes: readonly TreeNode[]): TreeNode[] {
  return nodes.flatMap((node) => {
    if (node.type === "proofMark" || node.children === undefined) return [node];
    node.children = withoutAsks(node.children);
    return node.type === "dispatchMark" ? node.children : [node];
  });
}

function keptAsItIs(node: TreeNode): () => void {
  const { children, value } = node;
  const kept = children && [...children];
  const within = kept?.filter((child) => child.type === "text" || canGiveSpaces(child)) ?? [];
  const puttingBack = within.map(keptAsItIs);
  return () => {
    if (kept) node.children = kept;
    node.value = value;
    for (const putBack of puttingBack) putBack();
  };
}

function spellMarkEdges(parent: TreeNode, writer: Writer): void {
  if (parent.children === undefined) return;
  if (parent.type === "proofMark") parent.children = withoutAsks(parent.children);
  const putBack = keptAsItIs(parent);
  const inner = leavesOf(parent, writer);
  let leaves = inner;
  let failed = boundariesNotSpelled(leaves, writer);
  if (moveSpacesOut(leaves, failed)) {
    leaves = leavesOf(parent, writer);
    failed = boundariesNotSpelled(leaves, writer);
  }
  if (failed.size > 0) {
    putBack();
    moveEverySpaceOut(parent);
    for (const { node } of inner) spellMarkEdges(node, writer);
    return;
  }
  for (const [index, { node, first, last }] of leaves.entries()) {
    if (node.type !== "text") {
      spellMarkEdges(node, writer);
      continue;
    }
    const next = leaves[index + 1];
    const endsInSpace = holdsSpaceAt(node, "last");
    const meetsSpaceInside =
      next?.first || (next?.node.type === "link" && holdsSpaceAt(next.node, "first"));
    const meetsReference = last || (!endsInSpace && meetsSpaceInside === true);
    const endsLinkInSpace = parent.type === "link" && next === undefined && endsInSpace;
    if (first || meetsReference || endsLinkInSpace)
      writer.edgedTexts.set(node, { first, last, meetsReference });
  }
}

const reference = (character: string) => (character ? `&#${character.codePointAt(0)};` : "");

function withAddressEscaped(written: string): string {
  let at = written.length;
  while (at > 0 && !unicodeWhitespace(written.charCodeAt(at - 1))) at--;
  return written.slice(0, at) + written.slice(at).replace(ADDRESS_START, "$1$2\\.");
}

function edgedText(text: string, edged: EdgedText, state: State, info: Info): string {
  const first = edged.first ? characterAt(text, "first") : "";
  const rest = text.slice(first.length);
  const last = edged.last ? characterAt(rest, "last") : "";
  let words = state.safe(rest.slice(0, rest.length - last.length), {
    ...info,
    before: first || info.before,
    after: last || info.after,
  });
  if (edged.meetsReference) words = withAddressEscaped(words);
  if (last && endsInAnEscape(words)) words += "\\";
  return reference(first) + words + reference(last);
}

export function writingMarkEdges(
  root: TreeNode,
  state: State,
  info: Info,
  write: () => string
): string {
  const edgedTexts: Writer["edgedTexts"] = new Map();
  const signOf = (mark: TreeNode) => {
    const handle: Handle & { readonly peek?: Handle } =
      state.handlers[mark.type as keyof State["handlers"]];
    const chosen = mark.marker || state.options[mark.type as "strong" | "emphasis"] || "*";
    return handle.peek?.(mark, undefined, state, info) ?? chosen;
  };
  const strong: Handle & { readonly peek?: Handle } = state.handlers.strong;
  const spellsLettersBesideSigns = strong.peek !== undefined;
  spellMarkEdges(root, { signOf, spellsLettersBesideSigns, edgedTexts });
  const ownText = state.handlers.text;
  state.handlers.text = (node, parent, textState, textInfo) => {
    const edged = edgedTexts.get(node);
    return edged === undefined
      ? ownText(node, parent, textState, textInfo)
      : edgedText(node.value, edged, textState, textInfo);
  };
  try {
    return write();
  } finally {
    state.handlers.text = ownText;
  }
}
