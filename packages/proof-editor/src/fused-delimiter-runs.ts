/**
 * Flanks attention runs in the writer's tree of a document holding a formula, after math's digit
 * pass, never in the live document. Adjacent attention nodes with the same marker fuse their
 * closer and opener into one run. mdast judges those delimiters separately. A fused run needs
 * matching letter classes on both sides in both Goldmark and micromark. References supply
 * punctuation to both readers and can require a reference at the other end of a one-character
 * text or outside its mark too. Each component of boundaries keeps, whole or not at all, the first
 * closure that names every character it references, by both readers' letters, then micromark's
 * alone, as Go's mathAttentionFlanks does. Where neither does, Go's writer tries Goldmark's closure
 * too, which its own reader needs; this one keeps the base writer's spelling of that component,
 * with no reference. A Goldmark reference can put punctuation just inside a run whose outside
 * character micromark reads as a letter, and the base writer (mdast-util-to-markdown's
 * encodeInfo) then spells that character as a reference as well, which reads back as U+FFFD where
 * no reference names it. Every other component keeps its own references.
 * A tree with no formula keeps the base writer's bytes.
 */
import type { State } from "mdast-util-to-markdown";
import {
  markdownLineEndingOrSpace,
  unicodePunctuation,
  unicodeWhitespace,
} from "micromark-util-character";

const referenceFirst = 1;
const referenceLast = 2;

const goldmarkLetter = 1;
const micromarkLetter = 2;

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
  /** Whether this boundary's component is gathered already. */
  grouped?: boolean;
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

// Goldmark's IsPunctRune and IsSpaceRune classify the whole code point, not a UTF-16 unit.
const goldmarkNeutral = /[\p{P}\p{S}\p{White_Space}]/u;

/** The mask names each reader that sees a letter rather than whitespace or punctuation. */
function letterReaders(edge: WrittenEdge): number {
  if (edge.referenced) return 0;
  let readers = goldmarkNeutral.test(edge.character) ? 0 : goldmarkLetter;
  // micromark's classifyCharacter uses one UTF-16 unit, never a truncated code point.
  const code = edge.character.charCodeAt(0);
  if (!(markdownLineEndingOrSpace(code) || unicodeWhitespace(code) || unicodePunctuation(code))) {
    readers |= micromarkLetter;
  }
  return readers;
}

/**
 * Whether a numeric reference to `character` reads back as it: Go's numericReferenceCharacter and
 * micromark's decodeNumericCharacterReference both decode a C0 control other than tab, line feed,
 * form feed and carriage return, U+007F to U+009F, a surrogate, a noncharacter and a code past
 * U+10FFFF to U+FFFD. This is that rule, clause for clause.
 */
function losslessReference(character: string): boolean {
  const code = character.codePointAt(0) ?? 0;
  return !(
    code < 9 ||
    code === 11 ||
    (code > 13 && code < 32) ||
    (code > 126 && code < 160) ||
    (code > 55295 && code < 57344) ||
    (code > 64975 && code < 65008) ||
    (code & 0xffff) === 0xffff ||
    (code & 0xffff) === 0xfffe ||
    code > 0x10ffff
  );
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
    const first = ends & referenceFirst ? edgeCharacter(value, false) : undefined;
    const last = ends & referenceLast ? edgeCharacter(value, true) : undefined;
    if (first !== undefined) written.push({ type: "dispatchNumericReference", value: first });
    child.value = value.slice(first?.length ?? 0, last === undefined ? undefined : -last.length);
    if (child.value !== "") written.push(child);
    if (last !== undefined) written.push({ type: "dispatchNumericReference", value: last });
  }
  if (written !== undefined) node.children = written;
}

export function flankFusedRuns(node: WriteNode, state: State): void {
  const pending: Boundary[] = [];
  // One component's boundaries, and after them those its closure queues again.
  const component: Boundary[] = [];
  // The edges the closure running now has referenced, staged until it ends.
  const staged: WrittenEdge[] = [];
  const references = new Map<WriteNode, number>();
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
  /**
   * Gathers the component that holds `seed`: boundaries joined by an edge a reference can change,
   * a text's own code point that some reader sees as a letter. Syntax, whitespace, punctuation and
   * a reference already written never change, and only a one-code-point text's edge stands beside
   * two boundaries, one on each side, so a longer text's two ends join nothing. A component by both
   * readers' letters is a union of whole components by either reader's letters.
   */
  function gather(seed: Boundary): void {
    seed.grouped = true;
    component.length = 0;
    component.push(seed);
    for (let at = 0; at < component.length; at++) {
      join(component[at].inside);
      join(component[at].outside);
    }
  }
  function join(edge: WrittenEdge): void {
    if (edge.text === undefined || letterReaders(edge) === 0) return;
    for (const pair of edge.boundaries ?? []) {
      if (pair.grouped) continue;
      pair.grouped = true;
      component.push(pair);
    }
  }
  /**
   * Runs the component's reference closure by `readers`' letters alone and reports whether every
   * reference it selects names its character. At the first that does not, it clears every
   * reference it staged and stops: a reference only takes letters away, so the closure selects
   * that edge in whatever order it meets the boundaries. Each staged edge was unreferenced before
   * the closure, since it selects only an edge that shows a letter, and such an edge belongs to
   * this component alone, so clearing them leaves every reference another component kept.
   */
  function closeComponent(readers: number): boolean {
    const size = component.length;
    staged.length = 0;
    let lossless = true;
    for (let index = 0; index < component.length; index++) {
      const { inside, outside, fused } = component[index];
      const insideLetters = letterReaders(inside) & readers;
      const outsideLetters = letterReaders(outside) & readers;
      let edge: WrittenEdge;
      if (fused && (insideLetters & ~outsideLetters) !== 0) {
        edge = inside;
      } else if ((outsideLetters & ~insideLetters) !== 0) {
        edge = outside;
      } else {
        continue;
      }
      if (edge.text === undefined) continue;
      if (!losslessReference(edge.character)) {
        for (const selected of staged) selected.referenced = false;
        lossless = false;
        break;
      }
      edge.referenced = true;
      staged.push(edge);
      // Each text edge becomes a reference at most once. Only its dependent boundaries re-enter
      // the worklist, at most once per endpoint, including the other end of a one-code-point text.
      for (const pair of edge.boundaries ?? []) component.push(pair);
    }
    component.length = size;
    return lossless;
  }
  /** Keeps the references of the closure that ran last. */
  function keep(): void {
    for (const { text, last } of staged) {
      if (text === undefined) continue;
      const end = last ? referenceLast : referenceFirst;
      references.set(text, (references.get(text) ?? 0) | end);
    }
  }
  /**
   * Flanks one unit's boundaries, those pending from `from` on, a component at a time, so the
   * order of its components decides nothing. Each component is one transaction: it keeps the first
   * of two closures over all its boundaries that names every character it references, by both
   * readers' letters and by micromark's alone, which this reader needs, and none where both fail,
   * so that component keeps the base writer's spelling. A reference that reads back as U+FFFD
   * loses its character, and the rest of a failed closure could break a run that the raw writing
   * reads, so a failed closure keeps none of its references, as Go's mathAttentionFlanks does.
   */
  function flank(from: number): void {
    for (let index = from; index < pending.length; index++) {
      const seed = pending[index];
      if (seed.grouped) continue;
      gather(seed);
      if (closeComponent(goldmarkLetter | micromarkLetter) || closeComponent(micromarkLetter)) {
        keep();
      }
    }
    pending.length = from;
  }
  // Cache each subtree's edges on the way up. Nested marks never cause another descent.
  function collect(node: WriteNode): WrittenNode {
    const from = pending.length;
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
    // A unit is one paragraph's, heading's or table cell's phrasing, through its marks and links:
    // the inline run Go's mathAttentionFlanks takes. Phrasing outside a textblock is the root's.
    if (
      node.type === "paragraph" ||
      node.type === "heading" ||
      node.type === "tableCell" ||
      node.type === "root"
    ) {
      flank(from);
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
  if (references.size > 0) writeReferences(node, references);
}
