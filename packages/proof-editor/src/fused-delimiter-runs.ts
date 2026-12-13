/**
 * Flanks attention runs in the writer's tree of a document holding a formula, after math's digit
 * pass, never in the live document: strong, emphasis and strikethrough alike. A strikethrough's
 * `~~` is judged by the same flanking as a `*` run, in each reader's own classes, without the
 * widening a `*` run takes beside mark syntax, has no alternate marker, and never fuses with a `*`
 * or `_` run. Adjacent attention nodes with the same marker fuse their closer and opener into one
 * run. mdast judges those delimiters separately. A fused run needs matching letter classes on both
 * sides in both Goldmark and micromark. References supply punctuation to both readers and can
 * require a reference at the other end of a one-character text or outside its mark too. Each
 * component of boundaries is one transaction, met in the unit's order, and keeps, whole or not at
 * all, the first of these that holds: the closure by both readers' letters, completed and checked
 * with the writer's own markers (`closeBoth`); then the standard alternate markers, strong written
 * with `_` and emphasis with `*`, then strong with `*` and emphasis with `_`, each a palette of
 * markers and references together (`tryPalette`), as Go's mathAttentionFlanks does. Each stands
 * only where every boundary of the component, and each unit edge its spans reach, holds in both
 * readers' own classes, whitespace apart from punctuation (`settle`). A junction inside a link label
 * is no boundary: the label takes no reference. These component choices are provisional: delimiter
 * pairing can cross a longer text. `attention-readback.ts` chooses a common writing among the
 * candidates Go's inlineWithEscapes tries, in its order.
 *
 * Every reference this write adds beside an attention run is decimal, as Go writes it: the
 * plan's, and a space or a tab just inside a strong, emphasis or strikethrough run, which Go's text
 * writer writes as one (`writeEdgeWhitespace`); the strong and emphasis handlers write none of
 * mdast-util-to-markdown's own (`writeAttentionUnencoded`). A palette's markers are this write's
 * own choice for whole strong and emphasis nodes, never a document attribute: the scanner, the
 * strong and emphasis handlers and their `peek` read one node-to-marker map (`spellMarkers`). A
 * tree with no formula keeps the base writer's bytes. The readers' rules for a character beside a
 * run are `./attention-rules`'s; this module walks the tree and plans with them.
 */
import type { Handle, State } from "mdast-util-to-markdown";
import {
  type AttentionWriting,
  copyWriting,
  unitTypes,
  type WriteNode,
} from "./attention-readback";
import {
  goldmarkClass,
  letter,
  losslessReference,
  micromarkClass,
  punctuation,
  runHolds,
  type Side,
  space,
} from "./attention-rules";

const referenceFirst = 1;
const referenceLast = 2;

const goldmarkLetter = 1;
const micromarkLetter = 2;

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
 * A junction a transaction reads: the syntax between two siblings, `previous` and `after`, and the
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
  /** How many leaves stand before the junction: its place in the unit's order. */
  position: number;
  /** The component this boundary belongs to, once gathered (`gather`). */
  group?: number;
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

/**
 * A component whose transaction holds but for the unit's end, which a later component may still
 * make hold (`endWaits`): its boundaries and group, its try, and the references and spans that
 * transaction kept, which `resume` takes back where the end fails once every component of the
 * unit has settled. Go's mathWait.
 */
interface Wait {
  boundaries: Boundary[];
  group: number;
  attempt: number;
  staged: WrittenEdge[];
  switched: Span[];
}

/** How many tries a component makes: `closeBoth`, then each palette. */
const tries = palettes.length + 1;

/**
 * The keys of a unit's start and end junctions; a junction between two siblings is keyed by the
 * later sibling, the node a boundary between them names as `after`.
 */
const unitStart = {};
const unitEnd = {};

/** A text's own characters no palette's run may touch, as in Go's junctionHolds. */
const attentionCharacters = new Set(["*", "_"]);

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

/** Whether a text is one code point, whose two ends are one character. */
function oneCodePoint(text: WriteNode): boolean {
  const value = text.value ?? "";
  return value !== "" && edgeCharacter(value, false)?.length === value.length;
}

/** The unit's order of two boundaries, in which Go's mathAttentionFlanks meets its junctions. */
function byPosition(a: Boundary, b: Boundary): number {
  return a.position - b.position;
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

/**
 * The inner edge of a mark only extends a run written with that same marker; a tilde inside a `*`
 * or `_` run is unknown, as micromark lets the run beside it flank both ways.
 */
function runEdge(node: WrittenNode | undefined, runMarker: string, last: boolean) {
  if (node?.marker !== undefined && node.marker !== runMarker) {
    return node.marker === "~" ? undefined : { character: node.marker };
  }
  return last ? node?.last : node?.first;
}

/** The mask names each reader that sees a letter rather than whitespace or punctuation. */
function letterReaders(edge: WrittenEdge): number {
  if (edge.referenced) return 0;
  return (
    (goldmarkClass(edge.character) === letter ? goldmarkLetter : 0) |
    (micromarkClass(edge.character) === letter ? micromarkLetter : 0)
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

const attentionTypes: Record<string, true | undefined> = {
  strong: true,
  emphasis: true,
  delete: true,
};

/**
 * Writes the space or tab that opens or ends a strong, emphasis or strikethrough node's own text,
 * just inside its delimiter run, as the decimal reference Go's text writer writes there
 * (needsInlineEscape's opener and closer): a delimiter beside whitespace opens or closes nothing.
 * It runs before the plan, so the planner reads each such edge as the punctuation it is written
 * as, as Go's mathWrittenEdges does, and every writing of the unit holds it.
 */
function writeEdgeWhitespace(node: WriteNode): void {
  for (const child of node.children ?? []) writeEdgeWhitespace(child);
  if (attentionTypes[node.type] !== true) return;
  const children = node.children ?? [];
  const first = edgeChild(node, false);
  const last = edgeChild(node, true);
  const edges = new Map<WriteNode, number>();
  for (const [text, end] of [
    [first, referenceFirst],
    [last, referenceLast],
  ] as const) {
    const character =
      text?.type === "text" ? edgeCharacter(text.value ?? "", end === referenceLast) : undefined;
    if (text !== undefined && (character === " " || character === "\t")) {
      edges.set(text, (edges.get(text) ?? 0) | end);
    }
  }
  if (edges.size === 0) return;
  const written: WriteNode[] = [];
  for (const child of children) {
    const ends = edges.get(child);
    if (ends === undefined) {
      written.push(child);
      continue;
    }
    let value = child.value ?? "";
    if (ends & referenceFirst) {
      written.push({ type: "dispatchNumericReference", value: value[0] });
      value = value.slice(1);
    }
    const tail =
      ends & referenceLast && value !== ""
        ? { type: "dispatchNumericReference", value: value.slice(-1) }
        : undefined;
    if (tail !== undefined) value = value.slice(0, -1);
    child.value = value;
    if (value !== "") written.push(child);
    if (tail !== undefined) written.push(tail);
  }
  node.children = written;
}

/**
 * Writes strong and emphasis as mdast-util-to-markdown's handlers do, without their encodeInfo:
 * in a document holding a formula a reference beside an attention run is the plan's or the text
 * writer's, decimal, as Go writes it, never the base writer's own hexadecimal one, which Go has no
 * counterpart of.
 */
function writeAttentionUnencoded(state: State): void {
  for (const type of ["strong", "emphasis"] as const) {
    const handle = state.handlers[type] as Handle & { peek?: Handle };
    state.handlers[type] = Object.assign(
      (...[node, , current, info]: Parameters<Handle>) => {
        const marker = current.options[type] ?? "*";
        const run = type === "strong" ? marker + marker : marker;
        const exit = current.enter(type);
        const tracker = current.createTracker(info);
        const before = tracker.move(run);
        const between = tracker.move(
          current.containerPhrasing(node as Parameters<State["containerPhrasing"]>[0], {
            after: marker,
            before,
            ...tracker.current(),
          })
        );
        const after = tracker.move(run);
        exit();
        return before + between + after;
      },
      { peek: handle.peek }
    );
  }
}

export function flankFusedRuns(node: WriteNode, state: State): AttentionWriting | undefined {
  writeEdgeWhitespace(node);
  writeAttentionUnencoded(state);
  let labels = 0;
  const pending: Boundary[] = [];
  const originals = new Map<WriteNode, WriteNode>();
  const originalLinks = new WeakMap<WriteNode, WriteNode>();
  // One component's boundaries, in the unit's order, and after them those its closure queues again.
  const component: Boundary[] = [];
  // How many components the walk has gathered, and the group of the one whose transactions run
  // now, which each of its boundaries holds.
  let groups = 0;
  let group = 0;
  // How many leaves the walk has collected, which places each boundary in the unit's order.
  let leaves = 0;
  // Reset at each unit, so an attention span with no sibling junction is checked too.
  let attentions = 0;
  // The edges the transaction running now has referenced, staged until it ends.
  const staged: WrittenEdge[] = [];
  const references = new Map<WriteNode, number>();
  const baseline: Palette = {
    strong: state.options.strong ?? "*",
    emphasis: state.options.emphasis ?? "*",
  };
  // The markers palettes chose, made at the first palette tried.
  let markers: Map<WriteNode, AttentionMarker> | undefined;
  function markerOf(node: WriteNode): string | undefined {
    if (node.type === "delete") return "~";
    if (node.type !== "strong" && node.type !== "emphasis") return undefined;
    return markers?.get(node) ?? baseline[node.type];
  }
  function boundary(
    inside: WrittenEdge | undefined,
    outside: WrittenEdge | undefined,
    fused: boolean,
    previous: WrittenNode,
    current: WrittenNode,
    position: number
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
      position,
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
   * readers' letters is a union of whole components by either reader's letters. Its boundaries go
   * in the unit's order, in which Go's mathAttentionFlanks meets a component's junctions.
   */
  function gather(seed: Boundary): void {
    group = ++groups;
    seed.group = group;
    component.length = 0;
    component.push(seed);
    for (let at = 0; at < component.length; at++) {
      join(component[at].inside);
      join(component[at].outside);
    }
    component.sort(byPosition);
  }
  function join(edge: WrittenEdge): void {
    if (edge.text === undefined || letterReaders(edge) === 0) return;
    for (const pair of edge.boundaries ?? []) {
      if (pair.group !== undefined) continue;
      pair.group = group;
      component.push(pair);
    }
  }
  /**
   * Runs the component's reference closure by both readers' letters and reports whether every
   * reference it selects names its character. At the first that does not, it clears every
   * reference it staged and stops: a reference only takes letters away, so the closure selects
   * that edge in whatever order it meets the boundaries. Each staged edge was unreferenced before
   * the closure, since it selects only an edge that shows a letter, and such an edge belongs to
   * this component alone, so clearing them leaves every reference another component kept.
   */
  function closeComponent(): boolean {
    const size = component.length;
    begin();
    let lossless = true;
    for (let index = 0; index < component.length; index++) {
      const { inside, outside, fused } = component[index];
      const insideLetters = letterReaders(inside);
      const outsideLetters = letterReaders(outside);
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
        unstage();
        lossless = false;
        break;
      }
      markReferenced(edge, true);
      staged.push(edge);
      // Each text edge becomes a reference at most once. Only its dependent boundaries re-enter
      // the worklist, at most once per endpoint, including the other end of a one-code-point text.
      for (const pair of edge.boundaries ?? []) component.push(pair);
    }
    component.length = size;
    return lossless;
  }
  /** Keeps the references of the transaction that ran last. */
  function keep(): void {
    for (const { text, last } of staged) {
      if (text === undefined) continue;
      const end = last ? referenceLast : referenceFirst;
      references.set(text, (references.get(text) ?? 0) | end);
    }
  }
  // The spans of the unit a transaction last read, by the junctions they open and close at.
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
  // A transaction's working state: the spans a palette writes with its markers; the references it
  // stages beside the edges (staged), by text and end, made at the first reference staged; the
  // boundaries it still meets; whether it reads the unit's start and end once the component's own
  // boundaries hold, and the unit's first and last leaves, whose one code point a reference can
  // change there; whether the unit's first pass lets it wait for the unit's end, and whether it
  // waits; the components that wait, and the unit's boundaries; and one junction's syntax.
  const switched: Span[] = [];
  let stagedEnds: Map<WriteNode, number> | undefined;
  const queue: Boundary[] = [];
  let checkStart = false;
  let checkEnd = false;
  let unitFirst: WriteNode | undefined;
  let unitLast: WriteNode | undefined;
  let deferring = true;
  let waiting = false;
  const waits: Wait[] = [];
  let unitBoundaries: Boundary[] = [];
  const tokens: (string | undefined)[] = [];
  const opening: boolean[] = [];
  /** Starts a transaction, with no reference staged, no unit edge to read yet, and no wait. */
  function begin(): void {
    staged.length = 0;
    stagedEnds?.clear();
    checkStart = false;
    checkEnd = false;
    waiting = false;
  }
  /** Takes back every reference the transaction running now staged. */
  function unstage(): void {
    for (const edge of staged) markReferenced(edge, false);
    staged.length = 0;
  }
  /** Whether a text's end is a reference now: kept, or staged by the transaction running now. */
  function referencedEnd(text: WriteNode, last: boolean): boolean {
    const ends = (references.get(text) ?? 0) | (stagedEnds?.get(text) ?? 0);
    if (oneCodePoint(text)) return ends !== 0;
    return (ends & (last ? referenceLast : referenceFirst)) !== 0;
  }
  function markReferenced(edge: WrittenEdge, referenced: boolean): void {
    const text = edge.text as WriteNode;
    const end = edge.last ? referenceLast : referenceFirst;
    edge.referenced = referenced;
    stagedEnds ??= new Map();
    const ends = stagedEnds.get(text) ?? 0;
    stagedEnds.set(text, referenced ? ends | end : ends & ~end);
  }
  /**
   * The syntax of `node` and its first or last descendants down to the leaf whose edge stands at
   * the junction, each strong and emphasis node's marker, a delete's `~`, or undefined for other
   * syntax, and the leaf, or undefined past an empty container.
   */
  function descend(node: WriteNode, last: boolean, opens: boolean): WriteNode | undefined {
    let current: WriteNode | undefined = node;
    while (current?.children !== undefined) {
      tokens.push(markerOf(current));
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
   * Every `*`, `_` or `~` run must flank in both readers, a `~` run as one strikethrough's `~~`.
   * A text's own delimiter beside it can pair with `*` or `_` or lengthen `~` past what either
   * reader reads. Go's mathAttentionClosure.junctionHolds.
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
      if (marker === "*" || marker === "_" || marker === "~") {
        let opens = false;
        let closes = false;
        for (let at = from; at <= to; at++) {
          if (opening[at]) opens = true;
          else closes = true;
        }
        const before = beside(from - 1);
        const after = beside(to + 1);
        const refused =
          marker === "~"
            ? to !== from || before.character === "~" || after.character === "~"
            : attentionCharacters.has(before.character ?? "") ||
              attentionCharacters.has(after.character ?? "");
        if (
          refused ||
          !before.known ||
          !after.known ||
          !runHolds(marker, opens, closes, before, after, "goldmark") ||
          !runHolds(marker, opens, closes, before, after, "micromark")
        ) {
          return false;
        }
      }
      from = to + 1;
    }
    return true;
  }
  /**
   * Whether a transaction may write `edge`, a junction's own edge of its `leaf`, as a reference: it
   * is that text's edge as the boundary shows it, unreferenced, shows some reader a letter, its
   * reference names it, and every boundary beside it is the component's.
   */
  function fixable(edge: WrittenEdge | undefined, leaf: WriteNode | undefined): boolean {
    return (
      edge !== undefined &&
      edge.text !== undefined &&
      edge.text === leaf &&
      !edge.referenced &&
      letterReaders(edge) !== 0 &&
      losslessReference(edge.character) &&
      (edge.boundaries ?? []).every((pair) => pair.group === group)
    );
  }
  /**
   * Gives a junction the first of its fixable edges, the left, the right, or both, whose
   * references make it hold, and reports whether one did. A referenced text of one code point
   * changes at its other end too: the boundary there goes back on the queue, and a unit edge there
   * is read once the component's own boundaries hold (`reachUnitEdge`). The unit's start and end
   * take no reference. Go's mathAttentionClosure.fixJunction.
   */
  function fixJunction(junction: Junction): boolean {
    if (junction.previous === undefined || junction.after === undefined) return false;
    const left = fixable(junction.left, leafOf(junction.previous, true))
      ? junction.left
      : undefined;
    const right = fixable(junction.right, leafOf(junction.after, false))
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
          for (const pair of edge.boundaries ?? []) {
            if (pair !== junction) queue.push(pair);
          }
          reachUnitEdge(edge);
        }
        return true;
      }
      for (const edge of edges) markReferenced(edge, false);
    }
    return false;
  }
  /**
   * Marks the unit's start or end, which takes no reference, for `settle` to read where a
   * reference to `edge` changes it: the edge's text is one code point and the unit's first or last
   * leaf, so its other end, the same character, stands there. Go's
   * mathAttentionClosure.readsRunEdge.
   */
  function reachUnitEdge(edge: WrittenEdge): void {
    const text = edge.text;
    if (text === undefined || !oneCodePoint(text)) return;
    if (text === unitFirst) checkStart = true;
    if (text === unitLast) checkEnd = true;
  }
  /**
   * Completes the transaction staged for the component, its markers and the references staged so
   * far, and reports whether it holds. The component's boundaries are met in the unit's order, and
   * each boundary beside an edge a reference changes again after those queued before it; one that
   * does not hold (`junctionHolds`) takes the first of its own edges whose references make it hold
   * (`fixJunction`). The unit's edges take no reference, so they are read only once every boundary
   * holds, never before a reference still queued could make them hold: the start where a span with
   * an end at a boundary of the component opens there, or where a reference changed the unit's
   * first leaf of one code point, and the end alike, a span whose marker the transaction keeps
   * among them. A junction another component owns is that component's to read. Where the end is
   * the one read that fails, and a later component may still reference the character beside it
   * (`endWaits`), the transaction holds for now and waits for every component to settle
   * (`decide`), while the unit's first pass lets it (`deferring`). Each reference takes an edge no
   * reference had and queues at most one boundary, and the queue is read once, from its front.
   * Go's mathAttentionClosure.settle.
   */
  function settle(unit: WriteNode): boolean {
    const index = spansOf(unit);
    for (const pair of component) {
      for (const span of index.opens.get(pair.after) ?? []) {
        if (span.close === unitEnd) checkEnd = true;
      }
      for (const span of index.closes.get(pair.after) ?? []) {
        if (span.open === unitStart) checkStart = true;
      }
    }
    unitFirst = leafOf(unit, false);
    unitLast = leafOf(unit, true);
    for (const edge of staged) reachUnitEdge(edge);
    queue.length = 0;
    for (const pair of component) queue.push(pair);
    for (let at = 0; at < queue.length; at++) {
      const junction = queue[at];
      if (!junctionHolds(junction) && !fixJunction(junction)) return false;
    }
    // Every boundary a reference changed was met again after it, so each holds; read them once
    // more before the unit's edges and the transaction stand.
    if (!component.every(junctionHolds)) return false;
    if (checkStart && !junctionHolds({ after: edgeChild(unit, false) })) return false;
    if (!checkEnd || junctionHolds({ previous: edgeChild(unit, true) })) return true;
    waiting = deferring && endWaits();
    return waiting;
  }
  /**
   * Whether the unit's end, read and failing, may still hold once the later components have
   * settled: the unit's last leaf is a text of one code point, unreferenced, that shows some
   * reader a letter its reference names, and the unit's last boundary, which shows it, belongs to
   * a component not gathered yet, which may reference it there. Only that component can change
   * the end's character. The unit's start never waits: only the unit's first component can change
   * the start's character, and no component comes before it. Go's mathAttentionClosure.endWaits.
   */
  function endWaits(): boolean {
    const last = unitLast;
    if (last === undefined || last.type !== "text" || !oneCodePoint(last)) return false;
    if (unitBoundaries.length === 0) return false;
    const pair = unitBoundaries[unitBoundaries.length - 1];
    const edge = pair.right;
    return (
      edge.text === last &&
      pair.group === undefined &&
      letterReaders(edge) !== 0 &&
      losslessReference(edge.character)
    );
  }
  /**
   * The component's transaction by both readers' letters. That closure (`closeComponent`) proves
   * only that each fused run shows the same letters on both its sides and that no unfused mark's
   * outside shows a letter its inside lacks: whitespace and punctuation are alike to it, and it
   * never references an unfused mark's inside edge. Its references stand only once `settle`
   * completes them with the writer's own markers, and where either fails every reference of the
   * transaction is taken back, the closure's own among them. Go's mathAttentionClosure.closeBoth.
   */
  function closeBoth(unit: WriteNode): boolean {
    if (!closeComponent()) return false;
    if (settle(unit)) return true;
    unstage();
    return false;
  }
  /** Takes back the references and markers of a palette that failed. */
  function dropPalette(): void {
    unstage();
    for (const span of switched) markers?.delete(span.node);
  }
  /**
   * Writes with `palette` each span the component owns, both its ends at the component's
   * boundaries or the unit's edges, where that changes its marker, then settles the transaction
   * (`settle`). The markers and references stand together or not at all, and a palette that
   * changes no span fails. Go's mathAttentionClosure.tryPalette.
   */
  function tryPalette(unit: WriteNode, palette: Palette): boolean {
    const index = spansOf(unit);
    const keys = new Set<object>();
    for (const pair of component) keys.add(pair.after);
    markers ??= new Map();
    const chosen = markers;
    switched.length = 0;
    begin();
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
    if (settle(unit)) return true;
    dropPalette();
    return false;
  }
  /** Whether the component's try `attempt` holds; a palette equal to the writer's own is no try. */
  function attemptHolds(unit: WriteNode, attempt: number): boolean {
    if (attempt === 0) return closeBoth(unit);
    const palette = palettes[attempt - 1];
    if (palette.strong === baseline.strong && palette.emphasis === baseline.emphasis) return false;
    return tryPalette(unit, palette);
  }
  /**
   * Makes the component's tries from `from` on, in order, until one holds, and keeps it. A
   * transaction that holds but waits for the unit's end (`settle`) is kept for now, with what
   * `resume` needs to take it back. Go's mathAttentionClosure.decide.
   */
  function decide(unit: WriteNode, from: number): void {
    for (let attempt = from; attempt < tries; attempt++) {
      waiting = false;
      if (!attemptHolds(unit, attempt)) continue;
      keep();
      if (waiting) {
        waits.push({
          boundaries: component.slice(),
          group,
          attempt,
          staged: staged.slice(),
          switched: attempt === 0 ? [] : switched.slice(),
        });
      }
      return;
    }
  }
  /**
   * Decides, once every component of the unit has settled, the component of a transaction that
   * waited for the unit's end: where the end now holds, the transaction stands; otherwise exactly
   * its references and spans are taken back, and the component makes its later tries, which wait
   * no more, every other component's choice standing. Go's mathAttentionClosure.resume.
   */
  function resume(unit: WriteNode, wait: Wait): void {
    if (junctionHolds({ previous: edgeChild(unit, true) })) return;
    for (const edge of wait.staged) {
      const text = edge.text as WriteNode;
      const ends = (references.get(text) ?? 0) & ~(edge.last ? referenceLast : referenceFirst);
      edge.referenced = false;
      if (ends === 0) references.delete(text);
      else references.set(text, ends);
    }
    for (const span of wait.switched) markers?.delete(span.node);
    component.length = 0;
    for (const pair of wait.boundaries) component.push(pair);
    group = wait.group;
    decide(unit, wait.attempt + 1);
  }
  /**
   * Flanks one unit's boundaries, those pending from `from` on, a component at a time, in the
   * unit's order, as Go's mathAttentionFlanks meets them. Each component is one transaction: it
   * keeps the first that holds of the closure by both readers' letters, completed and checked
   * (`closeBoth`), then the alternate markers' palettes, and none where all fail, so that
   * component keeps the base writer's spelling. A reference that reads back as U+FFFD loses its
   * character, and the rest of a failed closure could break a run that the raw writing reads, so
   * a failed transaction keeps none of its references, as Go's mathAttentionFlanks does. Once every
   * component has settled, each one that waits for the unit's end is decided again, in the unit's
   * order (`resume`). Only the first pass lets a transaction wait, so no component waits twice,
   * and each makes each of its tries at most once.
   */
  function flank(from: number, unit: WriteNode, hasAttention: boolean): void {
    if (hasAttention) originals.set(unit, copyWriting(unit, originalLinks));
    unitBoundaries = pending.splice(from);
    unitBoundaries.sort(byPosition);
    for (const seed of unitBoundaries) {
      if (seed.group !== undefined) continue;
      gather(seed);
      decide(unit, 0);
    }
    deferring = false;
    for (const wait of waits) resume(unit, wait);
    waits.length = 0;
    deferring = true;
  }
  // Cache each subtree's edges on the way up. Nested marks never cause another descent.
  function collect(node: WriteNode): WrittenNode {
    const from = pending.length;
    const attentionFrom = attentions;
    if (attentionTypes[node.type] === true) attentions++;
    const linked = node.type === "link" || node.type === "linkReference";
    if (linked) labels++;
    let first: WrittenNode | undefined;
    let previous: WrittenNode | undefined;
    if (node.children === undefined) leaves++;
    for (const child of node.children ?? []) {
      // The junction before this child stands after every leaf collected so far.
      const position = leaves;
      const current = collect(child);
      if (emptyText(child)) continue;
      if (previous !== undefined && labels === 0) {
        if (previous.marker !== undefined && previous.marker === current.marker) {
          boundary(previous.last, current.first, true, previous, current, position);
        } else {
          if (previous.marker !== undefined && child.type === "text") {
            boundary(previous.last, current.first, false, previous, current, position);
          }
          if (current.marker !== undefined && previous.node.type === "text") {
            boundary(current.first, previous.last, false, previous, current, position);
          }
        }
      }
      first ??= current;
      previous = current;
    }
    if (linked) labels--;
    // A unit is one paragraph's, heading's or table cell's phrasing, through its marks and links:
    // the inline run Go's mathAttentionFlanks takes. Phrasing outside a textblock is the root's.
    if (unitTypes.has(node.type)) {
      flank(from, node, attentions !== attentionFrom);
      attentions = attentionFrom;
    }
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
  return originals.size > 0 ? { originals, links: originalLinks } : undefined;
}
