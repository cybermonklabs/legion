/**
 * Flanks attention runs in the writer's tree of a document holding a formula, after math's digit
 * pass, never in the live document. Adjacent attention nodes with the same marker fuse their
 * closer and opener into one run. mdast judges those delimiters separately, missing a letter beside
 * punctuation across that run. References supply punctuation, as Go's numericEntity does, and can
 * require a reference at the other end of a one-character text or outside its mark too.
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
  text?: WriteNode;
  last?: boolean;
  referenced?: boolean;
  boundaries?: Boundary[];
}

interface WrittenNode {
  node: WriteNode;
  marker?: string;
  first?: WrittenEdge;
  last?: WrittenEdge;
}

interface Boundary {
  inside: WrittenEdge;
  outside: WrittenEdge;
  fused: boolean;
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

/** Literal syntax beside a run; a tilde lets micromark's attention run flank both ways. */
function literalEdges(node: WriteNode): WrittenNode {
  let first: string | undefined;
  let last: string | undefined;
  switch (node.type) {
    case "text":
    case "html":
      first = edgeCharacter(node.value ?? "", false);
      last = edgeCharacter(node.value ?? "", true);
      break;
    case "math_inline":
      if (node.value) first = last = "$";
      break;
    case "inlineCode":
      first = last = "`";
      break;
    case "link":
      first = "[";
      last = ")";
      break;
    case "image":
      first = "!";
      last = ")";
      break;
    case "footnoteReference":
      first = "[";
      last = "]";
      break;
    case "proofMark":
    case "dispatchMark":
      first = "<";
      last = ">";
      break;
    case "dispatchNumericReference":
      first = "&";
      last = ";";
      break;
    case "dispatchMathBrace":
      first = "\\";
      last = "}";
      break;
  }
  const text = node.type === "text" ? node : undefined;
  const head = first === undefined ? undefined : { character: first, text };
  // Both ends of one code point share their dependencies and reference verdict.
  const tail =
    text !== undefined && node.value?.length === first?.length
      ? head
      : last === undefined
        ? undefined
        : { character: last, text, last: true };
  return { node, first: head, last: tail };
}

/** The inner edge of a mark only extends a run written with that same marker. */
function runEdge(node: WrittenNode | undefined, runMarker: string, last: boolean) {
  if (node?.marker !== undefined && node.marker !== runMarker) {
    return { character: node.marker };
  }
  return last ? node?.last : node?.first;
}

/** Match micromark's UTF-16 classification, not a truncated astral code point. */
function isLetter(edge: WrittenEdge): boolean {
  if (edge.referenced) return false;
  const code = edge.character.charCodeAt(0);
  return !(markdownLineEndingOrSpace(code) || unicodeWhitespace(code) || unicodePunctuation(code));
}

/** Split each changed text once, so many references in one parent do not shift its array. */
function writeReferences(node: WriteNode, references: Map<WriteNode, number>): void {
  const children = node.children;
  if (children === undefined) return;
  let written: WriteNode[] | undefined;
  for (const [index, child] of children.entries()) {
    writeReferences(child, references);
    const ends = references.get(child);
    if (ends === undefined) {
      written?.push(child);
      continue;
    }
    written ??= children.slice(0, index);
    const value = child.value ?? "";
    const first = ends & 1 ? edgeCharacter(value, false) : undefined;
    const last = ends & 2 ? edgeCharacter(value, true) : undefined;
    if (first !== undefined) written.push({ type: "dispatchNumericReference", value: first });
    child.value = value.slice(first?.length ?? 0, last === undefined ? undefined : -last.length);
    if (child.value !== "") written.push(child);
    if (last !== undefined) written.push({ type: "dispatchNumericReference", value: last });
  }
  if (written !== undefined) node.children = written;
}

export function flankFusedRuns(node: WriteNode, state: State): void {
  const pending: Boundary[] = [];
  function boundary(
    inside: WrittenEdge | undefined,
    outside: WrittenEdge | undefined,
    fused: boolean
  ) {
    if (inside === undefined || outside === undefined) return;
    const pair = { inside, outside, fused };
    inside.boundaries ??= [];
    outside.boundaries ??= [];
    inside.boundaries.push(pair);
    outside.boundaries.push(pair);
    pending.push(pair);
  }
  // Cache each subtree's edges on the way up. Nested marks never cause another descent.
  function collect(node: WriteNode): WrittenNode {
    let first: WrittenNode | undefined;
    let previous: WrittenNode | undefined;
    for (const child of node.children ?? []) {
      const current = collect(child);
      if (child.type === "text" && child.value === "") continue;
      if (previous !== undefined) {
        if (previous.marker !== undefined && previous.marker === current.marker) {
          boundary(previous.last, current.first, true);
        } else {
          if (previous.marker !== undefined && child.type === "text") {
            boundary(previous.last, current.first, false);
          }
          if (current.marker !== undefined && previous.node.type === "text") {
            boundary(current.first, previous.last, false);
          }
        }
      }
      first ??= current;
      previous = current;
    }
    const runMarker = marker(node, state);
    return runMarker === undefined
      ? literalEdges(node)
      : {
          node,
          marker: runMarker,
          first: runEdge(first, runMarker, false),
          last: runEdge(previous, runMarker, true),
        };
  }
  collect(node);
  const references = new Map<WriteNode, number>();
  for (let index = 0; index < pending.length; index++) {
    const { inside, outside, fused } = pending[index];
    const insideLetter = isLetter(inside);
    const outsideLetter = isLetter(outside);
    if (insideLetter === outsideLetter || (!fused && insideLetter)) continue;
    const edge = insideLetter ? inside : outside;
    if (edge.text === undefined) continue;
    edge.referenced = true;
    references.set(edge.text, (references.get(edge.text) ?? 0) | (edge.last ? 2 : 1));
    // Each text edge becomes a reference at most once. Only its dependent boundaries re-enter
    // the worklist, at most once per endpoint, including the other end of a one-code-point text.
    for (const pair of edge.boundaries ?? []) pending.push(pair);
  }
  if (references.size > 0) writeReferences(node, references);
}
