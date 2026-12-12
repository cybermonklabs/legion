/**
 * Flanks fused delimiter runs in the writer's tree of a document holding a formula, after math's
 * digit pass, never in the live document. Adjacent attention nodes with the same marker fuse their
 * closer and opener into one run. mdast judges those delimiters separately, missing a letter beside
 * punctuation across that run. Reference the letter as Go's numericEntity does, in math's
 * `dispatchNumericReference` node, so both ends are punctuation and both readers keep the marks.
 * A tree with no formula keeps the base writer's bytes.
 */
import type { State } from "mdast-util-to-markdown";
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";

interface WriteNode {
  type: string;
  value?: string;
  children?: WriteNode[];
}

interface WrittenEdge {
  character: string;
  text?: { parent: WriteNode; index: number };
}

function marker(node: WriteNode, state: State): string | undefined {
  if (node.type === "strong") return state.options.strong ?? "*";
  if (node.type === "emphasis") return state.options.emphasis ?? "*";
  return undefined;
}

/** The first or last code point, without splitting an astral character's surrogate pair. */
function edgeCharacter(value: string, last: boolean): string | undefined {
  let at = last ? value.length - 1 : 0;
  if (last && at > 0 && (value.codePointAt(at - 1) ?? 0) > 0xffff) at--;
  const code = value.codePointAt(at);
  return code === undefined ? undefined : String.fromCodePoint(code);
}

/** The written character beside a fused run, through marks that extend that same run. */
function writtenEdge(
  node: WriteNode,
  runMarker: string,
  last: boolean,
  state: State
): WrittenEdge | undefined {
  let parent: WriteNode | undefined;
  let index = 0;
  while (marker(node, state) === runMarker) {
    const children = node.children;
    if (children === undefined) return undefined;
    index = last ? children.length - 1 : 0;
    while (children[index]?.type === "text" && children[index].value === "") {
      index += last ? -1 : 1;
    }
    const child = children[index];
    if (child === undefined) return undefined;
    parent = node;
    node = child;
  }
  switch (node.type) {
    case "text": {
      const character = edgeCharacter(node.value ?? "", last);
      return character === undefined
        ? undefined
        : {
            character,
            text: parent === undefined ? undefined : { parent, index },
          };
    }
    case "html": {
      const character = edgeCharacter(node.value ?? "", last);
      return character === undefined ? undefined : { character };
    }
    case "math_inline":
      return node.value ? { character: "$" } : undefined;
    case "inlineCode":
      return { character: "`" };
    case "link":
      return { character: last ? ")" : "[" };
    case "image":
      return { character: last ? ")" : "!" };
    case "footnoteReference":
      return { character: last ? "]" : "[" };
    case "delete":
      return { character: "~" };
    case "strong":
    case "emphasis":
      return { character: marker(node, state) ?? "*" };
    case "proofMark":
    case "dispatchMark":
      return { character: last ? ">" : "<" };
    case "dispatchNumericReference":
      return { character: last ? ";" : "&" };
    case "dispatchMathBrace":
      return { character: last ? "}" : "\\" };
    default:
      return undefined;
  }
}

/** mdast references edge whitespace, so its written boundary counts as punctuation too. */
function isLetter(character: string): boolean {
  const code = character.codePointAt(0) ?? null;
  return !(markdownLineEndingOrSpace(code) || unicodeWhitespace(code) || unicodePunctuation(code));
}

function referenceLetter(edge: WrittenEdge, last: boolean): void {
  const children = edge.text?.parent.children;
  if (children === undefined || edge.text === undefined) return;
  const index = edge.text.index;
  const text = children[index];
  const value = text.value ?? "";
  text.value = last ? value.slice(0, -edge.character.length) : value.slice(edge.character.length);
  const reference: WriteNode = { type: "dispatchNumericReference", value: edge.character };
  if (text.value === "") children.splice(index, 1, reference);
  else children.splice(last ? index + 1 : index, 0, reference);
}

export function flankFusedRuns(node: WriteNode, state: State): void {
  const children = node.children;
  if (children === undefined) return;
  let previous: WriteNode | undefined;
  for (const child of children) {
    flankFusedRuns(child, state);
    if (child.type === "text" && child.value === "") continue;
    const runMarker = previous === undefined ? undefined : marker(previous, state);
    if (previous !== undefined && runMarker !== undefined && marker(child, state) === runMarker) {
      const left = writtenEdge(previous, runMarker, true, state);
      const right = writtenEdge(child, runMarker, false, state);
      if (left !== undefined && right !== undefined) {
        const leftLetter = isLetter(left.character);
        const rightLetter = isLetter(right.character);
        if (leftLetter !== rightLetter) referenceLetter(leftLetter ? left : right, leftLetter);
      }
    }
    previous = child;
  }
}
