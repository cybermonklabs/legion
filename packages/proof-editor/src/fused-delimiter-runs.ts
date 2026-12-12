/**
 * Flanks attention runs in the writer's tree of a document holding a formula, after math's digit
 * pass, never in the live document. Adjacent attention nodes with the same marker fuse their
 * closer and opener into one run. mdast judges those delimiters separately. A fused run needs
 * matching letter classes on both sides in both Goldmark and micromark. References supply
 * punctuation to both readers and can require a reference at the other end of a one-character
 * text or outside its mark too. Each component of boundaries keeps, whole or not at all, the first
 * closure that names every character it references: by both readers' letters; then the standard
 * alternate markers, strong written with `_` and emphasis with `*`, then strong with `*` and
 * emphasis with `_`, each a palette of markers and references together (`tryPalette`); then
 * micromark's letters alone, as Go's mathAttentionFlanks does. Where none does, Go's writer tries
 * Goldmark's closure too, which its own reader needs, and keeps it only where its own reader reads
 * it back; this one keeps the base writer's spelling of that component, with no reference. A
 * Goldmark reference can put punctuation just inside a run whose outside character micromark reads
 * as a letter, and the base writer (mdast-util-to-markdown's encodeInfo) then spells that
 * character as a reference as well, which reads back as U+FFFD where no reference names it. Every
 * other component keeps its own references.
 *
 * A palette's markers are this write's own choice for whole strong and emphasis nodes, never a
 * document attribute: the scanner, the strong and emphasis handlers and their `peek` read one
 * node-to-marker map (`spellMarkers`). A tree with no formula keeps the base writer's bytes.
 */
import type { Handle, State } from "mdast-util-to-markdown";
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

/**
 * A junction a palette meets: the syntax between two siblings, `previous` and `after`, and the
 * edges they show there, or the unit's start, with no `previous`, or its end, with no `after`.
 */
interface Junction {
  previous?: WriteNode;
  after?: WriteNode;
  left?: WrittenEdge;
  right?: WrittenEdge;
}

interface Boundary extends Junction {
  inside: WrittenEdge;
  outside: WrittenEdge;
  fused: boolean;
  previous: WriteNode;
  after: WriteNode;
  left: WrittenEdge;
  right: WrittenEdge;
  /** Whether this boundary's component is gathered already. */
  grouped?: boolean;
}

type AttentionMarker = "*" | "_";

interface Palette {
  strong: AttentionMarker;
  emphasis: AttentionMarker;
}

/** The alternate markers a component tries, in order, after the writer's own; Go's mathPalettes. */
const palettes: Palette[] = [
  { strong: "_", emphasis: "*" },
  { strong: "*", emphasis: "_" },
];

/**
 * A strong or emphasis node's written span, by the junctions it opens and closes at: the key of a
 * junction between two siblings is the later sibling, and the unit's start and end have their own.
 */
interface Span {
  node: WriteNode;
  open: object;
  close: object;
}

/** A unit's spans, by the junction each opens at and the one each closes at. */
interface SpanIndex {
  unit: WriteNode;
  opens: Map<object, Span[]>;
  closes: Map<object, Span[]>;
}

/** The nodes whose phrasing is one unit: the inline run Go's mathAttentionFlanks takes. */
const unitTypes = new Set(["paragraph", "heading", "tableCell", "root"]);

/**
 * The keys of a unit's start and end junctions; a junction between two siblings is keyed by the
 * later sibling, the node a boundary between them names as `after`.
 */
const unitStart = {};
const unitEnd = {};

/** A text's own characters no palette's run may touch, as in Go's junctionHolds. */
const attentionCharacters = new Set(["*", "_"]);

/** The classes an attention run's flanking reads beside it; Go's attentionClass. */
const letter = 0;
const space = 1;
const punctuation = 2;

/** What stands beside a run: its class to each reader, and whether it is syntax that widens it. */
interface Side {
  goldmark: number;
  micromark: number;
  marker: boolean;
  known: boolean;
  /** A text's own character, unreferenced. */
  character?: string;
}

const lineEdge: Side = { goldmark: space, micromark: space, marker: false, known: true };
const syntax: Side = { goldmark: punctuation, micromark: punctuation, marker: false, known: true };
const unknownSide: Side = { goldmark: letter, micromark: letter, marker: false, known: false };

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
const goldmarkSpace = /\p{White_Space}/u;
const goldmarkPunctuation = /[\p{P}\p{S}]/u;

/** The mask names each reader that sees a letter rather than whitespace or punctuation. */
function letterReaders(edge: WrittenEdge): number {
  if (edge.referenced) return 0;
  return (
    (goldmarkClass(edge.character) === letter ? goldmarkLetter : 0) |
    (micromarkClass(edge.character) === letter ? micromarkLetter : 0)
  );
}

/** Goldmark's class of the whole code point; Go's goldmarkClass. */
function goldmarkClass(character: string): number {
  if (goldmarkSpace.test(character)) return space;
  if (goldmarkPunctuation.test(character)) return punctuation;
  return letter;
}

/** micromark's classifyCharacter of one UTF-16 unit, a surrogate a letter; Go's micromarkClass. */
function micromarkClass(character: string): number {
  const code = character.charCodeAt(0);
  if (markdownLineEndingOrSpace(code) || unicodeWhitespace(code)) return space;
  if (unicodePunctuation(code)) return punctuation;
  return letter;
}

/**
 * Whether a run of `marker` between `beside` and `after` can open where `opens` and close where
 * `closes`, in `reader`'s classes, as micromark's attention judges it: by its flanking, widened by
 * mark syntax of `*`, `_` or `~` on either side, and for `_`, which opens only with no letter
 * before it, or where it cannot close, and closes only with no letter after it, or where it cannot
 * open. Go's attentionRunHolds, which its editorRules reader shares.
 */
function runHolds(
  marker: string,
  opens: boolean,
  closes: boolean,
  beside: Side,
  after: Side,
  reader: "goldmark" | "micromark"
): boolean {
  const left = beside[reader];
  const right = after[reader];
  let open = (right !== space && (right !== punctuation || left !== letter)) || after.marker;
  let close = (left !== space && (left !== punctuation || right !== letter)) || beside.marker;
  if (marker === "_") {
    [open, close] = [open && (left !== letter || !close), close && (right !== letter || !open)];
  }
  return (!opens || open) && (!closes || close);
}

/**
 * Whether the base writer's encodeInfo writes a character beside a marker as a reference of its
 * own, given the classes outside and inside it: Go writes no such reference, so a palette is kept
 * only where none of its markers asks for one. Go's attentionEncodes.
 */
function encodes(outside: number, inside: number, marker: string): boolean {
  return outside === letter ? inside !== letter || marker === "_" : inside === space;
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

/** Whether a text is empty, which the scanner and the writer pass over. */
function emptyText(node: WriteNode): boolean {
  return node.type === "text" && node.value === "";
}

/** The first or last child of `node` that is not an empty text. */
function edgeChild(node: WriteNode, last: boolean): WriteNode | undefined {
  const children = node.children ?? [];
  for (let index = 0; index < children.length; index++) {
    const child = children[last ? children.length - 1 - index : index];
    if (!emptyText(child)) return child;
  }
  return undefined;
}

/** The leaf at the first or last edge of `node`, or undefined past an empty container. */
function leafOf(node: WriteNode, last: boolean): WriteNode | undefined {
  let current: WriteNode | undefined = node;
  while (current?.children !== undefined) current = edgeChild(current, last);
  return current;
}

/**
 * Wraps the writer's strong and emphasis handlers, and their `peek`, so that each node is written
 * with its own marker: the palette's where one chose it, and the writer's own, as this write
 * began, otherwise. Each sets the option for its own node alone and restores it, so a parent's
 * choice never reaches a descendant, and the document's options stay as they were.
 */
function spellMarkers(
  state: State,
  markers: Map<WriteNode, AttentionMarker>,
  baseline: Palette
): void {
  for (const type of ["strong", "emphasis"] as const) {
    const handle = state.handlers[type] as Handle & { peek?: Handle };
    const peek = handle.peek ?? handle;
    const spelled = (node: WriteNode, write: () => string): string => {
      const previous = state.options[type];
      state.options[type] = markers.get(node) ?? baseline[type];
      try {
        return write();
      } finally {
        state.options[type] = previous;
      }
    };
    state.handlers[type] = Object.assign(
      (...args: Parameters<Handle>) => spelled(args[0], () => handle(...args)),
      { peek: (...args: Parameters<Handle>) => spelled(args[0], () => peek(...args)) }
    );
  }
}

export function flankFusedRuns(node: WriteNode, state: State): void {
  const pending: Boundary[] = [];
  // One component's boundaries, and after them those its closure queues again.
  const component: Boundary[] = [];
  // The edges the closure running now has referenced, staged until it ends.
  const staged: WrittenEdge[] = [];
  const references = new Map<WriteNode, number>();
  const baseline: Palette = {
    strong: state.options.strong ?? "*",
    emphasis: state.options.emphasis ?? "*",
  };
  // The markers palettes chose, made at the first palette tried.
  let markers: Map<WriteNode, AttentionMarker> | undefined;
  function markerOf(node: WriteNode): string | undefined {
    if (node.type !== "strong" && node.type !== "emphasis") return undefined;
    return markers?.get(node) ?? baseline[node.type];
  }
  function boundary(
    inside: WrittenEdge | undefined,
    outside: WrittenEdge | undefined,
    fused: boolean,
    previous: WrittenNode,
    current: WrittenNode
  ) {
    if (inside === undefined || outside === undefined) return;
    // In every kind of boundary the left edge is the earlier sibling's last, the right one the
    // later sibling's first.
    const left = previous.last as WrittenEdge;
    const right = current.first as WrittenEdge;
    const pair = {
      inside,
      outside,
      fused,
      previous: previous.node,
      after: current.node,
      left,
      right,
    };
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
  // The spans of the unit a palette last read, by the junctions they open and close at.
  let spans: SpanIndex | undefined;
  function spansOf(unit: WriteNode) {
    if (spans?.unit === unit) return spans;
    const opens = new Map<object, Span[]>();
    const closes = new Map<object, Span[]>();
    const add = (map: Map<object, Span[]>, key: object, span: Span) => {
      const list = map.get(key);
      if (list === undefined) map.set(key, [span]);
      else list.push(span);
    };
    // A first child opens at its parent's opening junction, and a last child closes at its
    // parent's closing one.
    const walk = (parent: WriteNode, open: object, close: object): void => {
      const children = parent.children ?? [];
      let first = true;
      for (let index = 0; index < children.length; index++) {
        const child = children[index];
        if (emptyText(child)) continue;
        let next = index + 1;
        while (next < children.length && emptyText(children[next])) next++;
        const childOpen = first ? open : child;
        const childClose = next < children.length ? children[next] : close;
        first = false;
        if (child.type === "strong" || child.type === "emphasis") {
          const span = { node: child, open: childOpen, close: childClose };
          add(opens, childOpen, span);
          add(closes, childClose, span);
        }
        if (child.children !== undefined && !unitTypes.has(child.type)) {
          walk(child, childOpen, childClose);
        }
      }
    };
    walk(unit, unitStart, unitEnd);
    spans = { unit, opens, closes };
    return spans;
  }
  // A palette's working state: the spans it writes with its markers, the references it stages
  // beside the edges (staged), by text and end, made at its first reference, and one junction's
  // syntax.
  const switched: Span[] = [];
  let paletteEnds: Map<WriteNode, number> | undefined;
  const tokens: (string | undefined)[] = [];
  const opening: boolean[] = [];
  /** Whether a text's end is a reference now: kept, or staged by the palette running now. */
  function referencedEnd(text: WriteNode, last: boolean): boolean {
    const ends = (references.get(text) ?? 0) | (paletteEnds?.get(text) ?? 0);
    const value = text.value ?? "";
    if (edgeCharacter(value, false)?.length === value.length) return ends !== 0;
    return (ends & (last ? referenceLast : referenceFirst)) !== 0;
  }
  function markReferenced(edge: WrittenEdge, referenced: boolean): void {
    const text = edge.text as WriteNode;
    const end = edge.last ? referenceLast : referenceFirst;
    edge.referenced = referenced;
    paletteEnds ??= new Map();
    const ends = paletteEnds.get(text) ?? 0;
    paletteEnds.set(text, referenced ? ends | end : ends & ~end);
  }
  /**
   * The syntax of `node` and its first or last descendants down to the leaf whose edge stands at
   * the junction, each strong and emphasis node's marker, a delete's `~`, or undefined for other
   * syntax, and the leaf, or undefined past an empty container.
   */
  function descend(node: WriteNode, last: boolean, opens: boolean): WriteNode | undefined {
    let current: WriteNode | undefined = node;
    while (current?.children !== undefined) {
      tokens.push(current.type === "delete" ? "~" : markerOf(current));
      opening.push(opens);
      current = edgeChild(current, last);
    }
    return current;
  }
  function leafSide(leaf: WriteNode, last: boolean, edge: WrittenEdge | undefined): Side {
    const written = literalEdges(leaf);
    const character = (last ? written.last : written.first)?.character;
    if (character === undefined) return unknownSide;
    if (leaf.type !== "text") return syntax;
    const referenced = edge?.text === leaf ? edge.referenced === true : referencedEnd(leaf, last);
    if (referenced) return syntax;
    return {
      goldmark: goldmarkClass(character),
      micromark: micromarkClass(character),
      marker: false,
      known: true,
      character,
    };
  }
  /**
   * Whether a junction holds under the markers and references chosen now: every `*` or `_` run of
   * its marks can open and close as they need in both readers, beside known characters; no run
   * touches a text's own `*` or `_`, which Go's escapes do not keep apart from every run, as this
   * writer's do, and which can pair with a run of its own character; and no marker asks
   * the base writer for a reference of its own. Marks close innermost first, then open outermost
   * first. Go's mathAttentionClosure.junctionHolds.
   */
  function junctionHolds(junction: Junction): boolean {
    tokens.length = 0;
    opening.length = 0;
    let left = lineEdge;
    let right = lineEdge;
    if (junction.previous !== undefined) {
      const leaf = descend(junction.previous, true, false);
      if (leaf === undefined) return false;
      tokens.reverse();
      opening.reverse();
      left = leafSide(leaf, true, junction.left);
    }
    if (junction.after !== undefined) {
      const leaf = descend(junction.after, false, true);
      if (leaf === undefined) return false;
      right = leafSide(leaf, false, junction.right);
    }
    const count = tokens.length;
    const beside = (at: number): Side =>
      at < 0 ? left : at >= count ? right : { ...syntax, marker: tokens[at] !== undefined };
    for (let from = 0; from < count; ) {
      let to = from;
      while (to + 1 < count && tokens[to + 1] === tokens[from]) to++;
      const marker = tokens[from];
      if (marker === "*" || marker === "_") {
        let opens = false;
        let closes = false;
        for (let at = from; at <= to; at++) {
          if (opening[at]) opens = true;
          else closes = true;
        }
        const before = beside(from - 1);
        const after = beside(to + 1);
        if (
          !before.known ||
          !after.known ||
          attentionCharacters.has(before.character ?? "") ||
          attentionCharacters.has(after.character ?? "") ||
          !runHolds(marker, opens, closes, before, after, "goldmark") ||
          !runHolds(marker, opens, closes, before, after, "micromark")
        ) {
          return false;
        }
      }
      from = to + 1;
    }
    for (let at = 0; at < count; at++) {
      const marker = tokens[at];
      if (marker !== "*" && marker !== "_") continue;
      const before = beside(at - 1);
      const after = beside(at + 1);
      const [outside, inside] = opening[at] ? [before, after] : [after, before];
      if (encodes(outside.micromark, inside.micromark, marker)) return false;
    }
    return true;
  }
  /**
   * Whether a palette may write `edge`, a junction's own edge of its `leaf`, as a reference: it is
   * that text's edge as the boundary shows it, unreferenced, shows some reader a letter, its
   * reference names it, and every boundary beside it is the component's.
   */
  function fixable(
    edge: WrittenEdge | undefined,
    leaf: WriteNode | undefined,
    owned: Set<Boundary>
  ): boolean {
    return (
      edge !== undefined &&
      edge.text !== undefined &&
      edge.text === leaf &&
      !edge.referenced &&
      letterReaders(edge) !== 0 &&
      losslessReference(edge.character) &&
      (edge.boundaries ?? []).every((pair) => owned.has(pair))
    );
  }
  /**
   * Gives a junction the first of its fixable edges, the left, the right, or both, whose
   * references make it hold, queues the boundaries beside each, and reports whether one did. The
   * unit's start and end take no reference. Go's mathAttentionClosure.fixJunction.
   */
  function fixJunction(junction: Junction, owned: Set<Boundary>, queue: Junction[]): boolean {
    if (junction.previous === undefined || junction.after === undefined) return false;
    const left = fixable(junction.left, leafOf(junction.previous, true), owned)
      ? junction.left
      : undefined;
    const right = fixable(junction.right, leafOf(junction.after, false), owned)
      ? junction.right
      : undefined;
    for (const [useLeft, useRight] of [
      [true, false],
      [false, true],
      [true, true],
    ] as const) {
      if ((useLeft && left === undefined) || (useRight && right === undefined)) continue;
      const edges: WrittenEdge[] = [];
      if (useLeft && left !== undefined) edges.push(left);
      if (useRight && right !== undefined) edges.push(right);
      for (const edge of edges) markReferenced(edge, true);
      if (junctionHolds(junction)) {
        for (const edge of edges) {
          staged.push(edge);
          for (const pair of edge.boundaries ?? []) queue.push(pair);
        }
        return true;
      }
      for (const edge of edges) markReferenced(edge, false);
    }
    return false;
  }
  /** Takes back the references and markers of a palette that failed. */
  function dropPalette(): void {
    for (const edge of staged) markReferenced(edge, false);
    staged.length = 0;
    for (const span of switched) markers?.delete(span.node);
  }
  /**
   * Writes with `palette` each span the component owns, both its ends at the component's
   * boundaries or the unit's edges, where that changes its marker, then runs a closure of
   * references over the component's junctions, and the unit's edges such a span reaches, so that
   * each holds (`junctionHolds`). The markers and references stand together or not at all, and a
   * palette that changes no span fails. Go's mathAttentionClosure.tryPalette.
   */
  function tryPalette(unit: WriteNode, palette: Palette): boolean {
    const index = spansOf(unit);
    const owned = new Set<Boundary>(component);
    const keys = new Set<object>();
    for (const pair of component) keys.add(pair.after);
    markers ??= new Map();
    const chosen = markers;
    switched.length = 0;
    staged.length = 0;
    paletteEnds?.clear();
    const write = (span: Span) => {
      const wanted = palette[span.node.type as keyof Palette];
      if (markerOf(span.node) === wanted) return;
      chosen.set(span.node, wanted);
      switched.push(span);
    };
    for (const pair of component) {
      for (const span of index.opens.get(pair.after) ?? []) {
        if (span.close === unitEnd || keys.has(span.close)) write(span);
      }
      for (const span of index.closes.get(pair.after) ?? []) {
        if (span.open === unitStart) write(span);
      }
    }
    if (switched.length === 0) return false;
    const junctions: Junction[] = [...component];
    if (switched.some((span) => span.open === unitStart)) {
      junctions.push({ after: edgeChild(unit, false) });
    }
    if (switched.some((span) => span.close === unitEnd)) {
      junctions.push({ previous: edgeChild(unit, true) });
    }
    const queue = junctions.slice();
    for (let junction = queue.pop(); junction !== undefined; junction = queue.pop()) {
      if (!junctionHolds(junction) && !fixJunction(junction, owned, queue)) {
        dropPalette();
        return false;
      }
    }
    // Every junction a reference changed was met again after it, so each holds; read them once
    // more, the unit's edges among them, before the palette stands.
    if (!junctions.every(junctionHolds)) {
      dropPalette();
      return false;
    }
    return true;
  }
  /** Tries the palettes that differ from the writer's own markers, in order. */
  function retryMarkers(unit: WriteNode): boolean {
    for (const palette of palettes) {
      if (palette.strong === baseline.strong && palette.emphasis === baseline.emphasis) continue;
      if (tryPalette(unit, palette)) return true;
    }
    return false;
  }
  /**
   * Flanks one unit's boundaries, those pending from `from` on, a component at a time, so the
   * order of its components decides nothing. Each component is one transaction: it keeps the first
   * that names every character it references of the closure by both readers' letters, the
   * alternate markers' palettes, and the closure by micromark's letters alone, which this reader
   * needs, and none where all fail, so that component keeps the base writer's spelling. A reference
   * that reads back as U+FFFD loses its character, and the rest of a failed closure could break a
   * run that the raw writing reads, so a failed closure keeps none of its references, as Go's
   * mathAttentionFlanks does.
   */
  function flank(from: number, unit: WriteNode): void {
    for (let index = from; index < pending.length; index++) {
      const seed = pending[index];
      if (seed.grouped) continue;
      gather(seed);
      if (
        closeComponent(goldmarkLetter | micromarkLetter) ||
        retryMarkers(unit) ||
        closeComponent(micromarkLetter)
      ) {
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
      if (emptyText(child)) continue;
      if (previous !== undefined) {
        if (previous.marker !== undefined && previous.marker === current.marker) {
          boundary(previous.last, current.first, true, previous, current);
        } else {
          if (previous.marker !== undefined && child.type === "text") {
            boundary(previous.last, current.first, false, previous, current);
          }
          if (current.marker !== undefined && previous.node.type === "text") {
            boundary(current.first, previous.last, false, previous, current);
          }
        }
      }
      first ??= current;
      previous = current;
    }
    // A unit is one paragraph's, heading's or table cell's phrasing, through its marks and links:
    // the inline run Go's mathAttentionFlanks takes. Phrasing outside a textblock is the root's.
    if (unitTypes.has(node.type)) flank(from, node);
    const runMarker = markerOf(node);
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
  if (markers !== undefined && markers.size > 0) spellMarkers(state, markers, baseline);
}
