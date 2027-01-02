import type { Comparison, Picture } from "../src/comparison";
import {
  buildView,
  type Cite,
  type Division,
  type FactLine,
  type FactNode,
  type Facts,
  type FaultFact,
  type FrameCount,
  hasOpenEnd,
  type KnownMissing,
  type OmittedSignal,
  ROOT,
  type SourceExcerpt,
  sourceExcerptKey,
  type ViewModel,
  type ViewNode,
} from "../src/model";
import type { PageWords } from "../src/page-words";
import { BoxViews } from "./box-views";
import { type ChangeTarget, comparisonUI } from "./compare";
import { comparisonNames } from "./comparison-names";
import { hasSpacingFinding, labelDetours } from "./diagram-spacing";
import { wireDiagramZoom } from "./diagram-zoom";
import { drawingHooks } from "./drawing-hooks";
import type { ExplorerFrame } from "./frame";
import {
  closeParallel,
  labelClearance,
  routeBetweenCards,
  routeThroughLabel,
  within,
} from "./label-route";
import { acrossRun, legibleRoutes } from "./legible-routes";
import { legibility, moreLegible, under } from "./route-score";
import { layoutSelectionView, routeSelectionView, selectionViewDimensions } from "./selection-view";
import { githubSourceLink } from "./source-link";
import {
  animateDepthStep,
  computeStackCounts,
  type RailHandle,
  renderFullStack,
  renderStackRail,
  runTurnToFlatMorph,
  runTurnToStackMorph,
  type StackContext,
  type StackEdge,
  type StackMorphSnapshot,
  type TopLayoutData,
} from "./stack-view";
import { layoutView, type Point, type Rect, type Side, touches } from "./view-layout";

interface Kind {
  key: string;
  kind: string;
  passed: boolean;
  rows: number;
  words: string;
  say: { one: string; many: string } | null;
  quiet: boolean;
  status: string;
  checkedAt: string | null;
  arrow?: string | null;
  state?: "right" | "wrong" | "changed" | "unchecked";
  line?: { one: string; many: string } | null;
  note?: string | null;
  hiddenFields?: string[];
  openEndStatus?: string;
}

interface AuthoredGridReport {
  unnamed: { id: string; name: string; kind: "piece" | "neighbour"; placed: boolean }[];
  missing: { id: string; row: number; column: number }[];
}
interface AcceptedRoomQuiet {
  key: string;
  count: number;
}

const NOT_PLACED_YET = "not-placed-yet";

interface Data
  extends Pick<
    PageWords,
    | "viewEdges"
    | "viewGrid"
    | "referenceArea"
    | "quietTopOnlyKinds"
    | "holdsByNoun"
    | "quietKeepOne"
    | "quietKeptBoxLine"
    | "roomQuiet"
    | "quietCountLine"
    | "pairWordsByAgent"
    | "rowLineWords"
    | "foldNames"
    | "nodeNotes"
    | "systemSummary"
    | "partnerCountWords"
    | "frameEndNote"
    | "viewPartNouns"
    | "viewKindNames"
    | "viewFrameLabels"
    | "outsideKinds"
    | "outsideRequestKinds"
    | "outsideBoxUses"
    | "outsideHostWords"
    | "partnerGroupKinds"
    | "countNouns"
    | "checkNames"
    | "corePinKinds"
    | "signalNotes"
    | "codeNotes"
    | "quietNames"
    | "quietOnlyBoxLine"
    | "programKinds"
    | "programLinkKind"
    | "crateKinds"
    | "programMembers"
    | "threadKinds"
    | "callKinds"
    | "faultKinds"
    | "faultStopKinds"
    | "frameKinds"
    | "directedKinds"
    | "undirectedKinds"
    | "directionNotes"
    | "arrowKey"
    | "pictureNotice"
    | "boxLines"
    | "labelLastKinds"
    | "nodeWords"
    | "faultWords"
    | "boxNotes"
    | "rowNotes"
  > {
  format: string;
  system: string;
  commit: string | null;
  builtAt: string | null;
  knownMissing: KnownMissing[];
  pairWords?: PageWords["pairWords"];
  phraseCheckedAt?: string;
  viewVisibleRows?: PageWords["viewVisibleRows"];
  viewReferenceAreas?: PageWords["viewReferenceAreas"];
  acceptedRooms?: PageWords["acceptedRooms"];
  boxChildCounts?: PageWords["boxChildCounts"];
  heldConnectionNotes?: PageWords["heldConnectionNotes"];
  foldWords?: PageWords["foldWords"];
  openLargestTopPart?: PageWords["openLargestTopPart"];
  drawnRule?: string;
  heldNoun?: string;
  drawLimit?: number;
  firstRoom?: string;
  heldKindNouns?: PageWords["heldKindNouns"];
  signalsNotDrawn: OmittedSignal[];
  nodes: Facts["nodes"];
  lines: FactLine[];
  gate: Facts["gate"];
  kinds: Kind[];
  heldBack: Facts["heldBack"];
  candidates: [string, string | null][];
  divisions: Division[];
  notes: Facts["notes"];
  partRenames?: Record<string, string>;
  comparison?: Comparison;
  held: { from: string; to: string; kind: string; why: string; state?: string; other?: boolean }[];
  repo?: {
    url: string;
    commit: string;
    short: string;
    date: string | null;
    lineMap: Record<string, Record<string, number>>;
    linkedSourceFiles?: string[];
  };
  codeExcerpts?: Record<string, Record<string, SourceExcerpt>>;
  about?: string[];
  agentNames?: Record<string, string[]>;
  closureKinds?: string[];
  otherImageWords?: { summary: string; short: string };
  insideCalls?: number;
  setAsideExample?: string;
  faultFacts?: FaultFact[];
  closureWords?: {
    say?: { one: string; many: string };
    line?: { one: string; many: string };
    when?: string;
  } | null;
  stackSlots?: PageWords["stackSlots"];
  sourceFileCount?: number;
  precomputedLayouts?: Record<
    string,
    {
      width: number;
      height: number;
      requiredWidth?: boolean;
      frame: Rect | null;
      cards: Record<string, Rect>;
      routes: Record<string, [number, number][]>;
      placed: Record<string, { rect: Rect; optIdx: number }>;
      order: string[];
      plan: string;
      gridWidth?: number;
      authoredGrid?: AuthoredGridReport;
      acceptedRoomQuiet?: AcceptedRoomQuiet[];
    }
  >;
}

const FONT_B =
  '600 13px -apple-system, BlinkMacSystemFont, "Segoe UI", "Inter", system-ui, sans-serif';
const FONT_B_AGENT = `italic ${FONT_B}`;
const FONT_S = '11px -apple-system, BlinkMacSystemFont, "Segoe UI", "Inter", system-ui, sans-serif';
const FONT_L =
  '600 12px -apple-system, BlinkMacSystemFont, "Segoe UI", "Inter", system-ui, sans-serif';
let D: Data;
let frame: ExplorerFrame;
let filesPromise: Promise<Record<string, string>> | null = null;
let facts: Facts;
let pieces: { id: string; parent: string | null }[];
let views: ViewModel[] = [];
let comparison: ReturnType<typeof wireComparison>;
let M: ViewModel;
const kindByKey = new Map<string, Kind>();

const st = {
  view: 0,
  room: ROOT,
  open: new Set<string>([ROOT]),
  focus: null as string | null,
  focusLine: null as string | null,
  sel: null as string | null,
  quiet: false,
  edit: false,
  stack: true,
};
let railHandle: RailHandle | null = null;
let lastFlatDepth = 0;
let renderedStackView: number | null = null;
let cachedStackEdges: {
  view: number;
  data: { topEdges: StackEdge[]; pieceEdges: StackEdge[] };
} | null = null;
const flatSvgCache = new Map<
  string,
  {
    svg: SVGSVGElement;
    lastPairs: Pair[];
    omittedPairs: Pair[];
    unchecked: Map<string, FactLine[]>;
    overflow: Node[];
    check: object;
  }
>();
const savedFlatSvgs = new WeakSet<SVGSVGElement>();
const runtimePrecomputed = new Map<string, NonNullable<Data["precomputedLayouts"]>[string]>();
const lastPointer = { x: -1, y: -1 };
let hoverGate: { until: number; x: number; y: number } | null = null;
function armHoverGate(ms: number) {
  const reduced =
    typeof window !== "undefined" &&
    window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
  hoverGate = { until: performance.now() + (reduced ? 0 : ms), x: lastPointer.x, y: lastPointer.y };
  traced.hover = null;
}
function isHoverGated(): boolean {
  return hoverGate !== null;
}
window.addEventListener(
  "pointermove",
  (e) => {
    lastPointer.x = e.clientX;
    lastPointer.y = e.clientY;
    if (
      hoverGate &&
      performance.now() >= hoverGate.until &&
      Math.hypot(e.clientX - hoverGate.x, e.clientY - hoverGate.y) >= 3
    ) {
      hoverGate = null;
    }
  },
  { capture: true, passive: true }
);

const $ = (id: string) => document.getElementById(id)!;
const canvasCtx = document.createElement("canvas").getContext("2d")!;
const textW = (s: string, font: string) => {
  canvasCtx.font = font;
  return Math.ceil(canvasCtx.measureText(s).width);
};
const esc = (s: unknown) =>
  String(s ?? "").replace(
    /[&<>"]/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]!
  );
const short = (s: string, n: number) =>
  s.length <= n
    ? s
    : (s.includes("/") || s.includes("::")) && !s.includes(" ")
      ? "…" + s.slice(-(n - 1))
      : s.slice(0, n - 1) + "…";

async function decode<T>(bytes: ArrayBuffer): Promise<T> {
  const maxExpandedBytes = 64 * 1024 * 1024;
  let size = 0;
  const limit = new TransformStream<Uint8Array, Uint8Array>({
    transform(chunk, controller) {
      size += chunk.byteLength;
      if (size > maxExpandedBytes) throw new Error("The architecture file is too large to open.");
      controller.enqueue(chunk);
    },
  });
  const stream = new Blob([bytes])
    .stream()
    .pipeThrough(new DecompressionStream("gzip"))
    .pipeThrough(limit);
  return new Response(stream).json();
}
function files(): Promise<Record<string, string>> {
  filesPromise ??= frame
    .requestSource()
    .then(decode<unknown>)
    .then((data) => {
      if (
        !data ||
        typeof data !== "object" ||
        Array.isArray(data) ||
        Object.values(data).some((source) => typeof source !== "string")
      ) {
        throw new Error("The source files could not be read.");
      }
      return data as Record<string, string>;
    })
    .catch((error: unknown) => {
      filesPromise = null;
      throw error;
    });
  return filesPromise;
}

function kindOf(l: FactLine): Kind {
  for (const g of l.gates) {
    const k = kindByKey.get(g);
    if (k) return k;
  }
  return (
    D.kinds.find((k) => k.kind === l.kind) ?? {
      key: l.kind,
      kind: l.kind,
      passed: false,
      rows: 0,
      words: l.kind,
      say: null,
      quiet: false,
      status: "",
      checkedAt: null,
    }
  );
}
function say(k: Kind, n: number): string {
  if (k.say) return n === 1 ? k.say.one : k.say.many.replace("{n}", String(n));
  return n > 1 ? `${k.words} ×${n}` : k.words;
}
function sayAlone(k: Kind, n: number): string {
  if (k.line) return n === 1 ? k.line.one : k.line.many.replace("{n}", String(n));
  return say(k, n).replace(/[\s,;:]+$/, "");
}
function hasHead(l: FactLine): boolean {
  if (kindOf(l).arrow === "none" || D.undirectedKinds?.includes(l.kind)) return false;
  return l.direction != null || (D.directedKinds?.includes(l.kind) ?? false);
}
function plainKind(k: Kind): string {
  return k.line?.one ?? k.words;
}
function kindWords(kind: string): string {
  const k = D.kinds.find((x) => x.kind === kind);
  return k ? plainKind(k) : kind.split("/").pop()!.replace(/-/g, " ");
}
function groupOf(l: FactLine) {
  return l.group ?? { key: l.kind, words: kindOf(l).words };
}

const uncheckedOfModel = new WeakMap<ViewModel, FactLine[]>();
function uncheckedDrawn(): FactLine[] {
  let rows = uncheckedOfModel.get(M);
  if (!rows) {
    rows = uncheckedRows(M.lines);
    uncheckedOfModel.set(M, rows);
  }
  return rows;
}
let uncheckedByLine = new Map<string, FactLine[]>();
function setUncheckedByLine(pairs: Pair[]) {
  uncheckedByLine = new Map(
    pairs
      .map(
        (pair) =>
          [pair.key, uncheckedRows(bundlesOf(pair).flatMap((bundle) => bundle.lines))] as const
      )
      .filter(([, rows]) => rows.length)
  );
}
function lineUnchecked(pair: Pair): FactLine[] {
  return (
    uncheckedByLine.get(pair.key) ??
    uncheckedRows(bundlesOf(pair).flatMap((bundle) => bundle.lines))
  );
}
const uncheckedSign = (n: number) => `${n.toLocaleString()} not checked`;
const uncheckedRows = (lines: FactLine[]) => lines.filter((line) => line.sinceCheck);
function checkedAtText(rows: FactLine[]) {
  const commits = new Set(rows.map((row) => row.checkedAt?.slice(0, 12)));
  const [commit] = commits;
  return commits.size === 1 && commit ? ` at ${commit}` : "";
}
function sinceWords(rows: FactLine[]) {
  const added = rows.filter((row) => row.sinceCheck === "new").length,
    changed = rows.length - added;
  if (added && changed)
    return `${added.toLocaleString()} new and ${changed.toLocaleString()} changed`;
  const word = added ? "new" : "changed";
  return rows.length === 1 ? word : `${rows.length.toLocaleString()} ${word}`;
}
function uncheckedSay(rows: FactLine[]) {
  return rows.length
    ? `${uncheckedSign(rows.length)}: ${sinceWords(rows)} since ${rows.length === 1 ? "its" : "their"} check${checkedAtText(rows)}`
    : "";
}
function uncheckedRule() {
  const rows = uncheckedDrawn();
  if (!rows.length) return "";
  const added = rows.filter((row) => row.sinceCheck === "new").length,
    changed = rows.length - added,
    one = rows.length === 1;
  const what =
    added && changed
      ? `${countText(added, "drawn connection")} ${added === 1 ? "is" : "are"} new and ${changed.toLocaleString()} changed`
      : added
        ? `${countText(added, "drawn connection")} ${added === 1 ? "is" : "are"} new`
        : `${countText(changed, "drawn connection")} changed`;
  return `${what} since ${one ? "its kind's check" : "their kinds' checks"}${checkedAtText(rows)}; nobody has checked ${one ? "it" : "them"}. A dot on the line opens its check details.`;
}
const uncheckedKeyHtml = `<span aria-hidden="true" style="color:var(--gap)">●</span> Not checked since the last review`;
function rowSinceSentence(line: FactLine) {
  if (D.phraseCheckedAt && line.checkedAt) {
    const mark = `Not checked since ${line.checkedAt.slice(0, 12)}.`;
    return line.unresolvedAnchor
      ? `${mark} The previous connection remains while its label has no confirmed place at this commit.`
      : mark;
  }
  const since = `${line.sinceCheck === "new" ? "New" : "Changed"} since the check${line.checkedAt ? ` at ${line.checkedAt.slice(0, 12)}` : ""}`;
  return line.uncountedBy?.length
    ? `${since}; that check has not read it again.`
    : `${since}; nobody has checked this connection since.`;
}
function uncheckedHtml(lines: FactLine[]) {
  const rows = uncheckedRows(lines);
  return rows.length
    ? ` <span class="gap" data-unchecked="${rows.length}">${esc(uncheckedSign(rows.length))}</span>`
    : "";
}
function uncheckedLineHtml(pair: Pair, listed: FactLine[]) {
  const rows = lineUnchecked(pair);
  if (D.phraseCheckedAt) {
    const label = lineCheckLabel(pair);
    return label ? `<p class="gap" data-unchecked-line>${esc(label)}.</p>` : "";
  }
  if (!rows.length) return "";
  const ids = new Set(listed.map((line) => line.id)),
    quiet = rows.filter((row) => !ids.has(row.id)).length,
    one = rows.length === 1;
  const hidden = !quiet
    ? ""
    : quiet === rows.length
      ? ` ${one ? "It is a quiet connection" : "They are quiet connections"}: “Show quiet lines” lists ${one ? "it" : "them"}.`
      : ` ${quiet.toLocaleString()} of them ${quiet === 1 ? "is a quiet connection" : "are quiet connections"}: “Show quiet lines” lists ${quiet === 1 ? "it" : "them"}.`;
  const nobody = rows.some((row) => row.uncountedBy?.length)
    ? ""
    : `; nobody has checked ${one ? "it" : "them"} since`;
  return `
    <p class="gap" data-unchecked-line>${esc(uncheckedSay(rows))}${nobody}.${esc(hidden)}</p>`;
}

const ancCache = new Map<string, string[]>();
function ancestors(id: string): string[] {
  let a = ancCache.get(id);
  if (a) return a;
  a = [];
  for (let c: string | null = id; c; c = M.nodes[c]?.parent ?? null) a.push(c);
  a.reverse();
  ancCache.set(id, a);
  return a;
}
const projections = new WeakMap<ViewModel, BoxViews>();
function boxViews() {
  let boxes = projections.get(M);
  if (!boxes) {
    const corePins = new Set(
      M.lines.filter((line) => D.corePinKinds?.includes(line.kind)).map((line) => line.to)
    );
    boxes = new BoxViews(M, D.nodeWords, !comparison?.focus, corePins, D.foldWords);
    projections.set(M, boxes);
  }
  return boxes;
}
let viewChildren: string[] = [];
let viewOutside: string[] = [];
let viewQuietOutside = new Set<string>();
let viewChildGroups = new Map<string, string[]>();
let viewSide = new Map<string, "left" | "right" | "bottom">();
let viewGroups = new Map<string, { name: string; outside: string[] }>();
interface ViewEnd {
  id: string;
  outside: boolean;
  outsideMember?: string;
}
let viewEnds = new Map<string, ViewEnd>();

function crossesBoxes(
  from: ViewEnd | undefined,
  to: ViewEnd | undefined,
  focused = false
): boolean {
  return (
    !!from &&
    !!to &&
    !(from.outside && to.outside) &&
    (focused || ((from.id !== st.room || to.outside) && (to.id !== st.room || from.outside)))
  );
}
function visibleTree(unbundle = false) {
  const boxes = boxViews();
  if (!M.nodes[st.room] && !boxes.group(st.room)) st.room = ROOT;
  st.open = new Set([ROOT, ...boxes.path(st.room)]);
  const scope = boxes.outerScope(st.room);
  const groupsInRoom = boxes.children(st.room);
  const authored = D.viewGrid?.[st.room];
  const authoredIds = new Set(authored?.flat());
  const children = groupsInRoom.flatMap((id) => {
    const members = boxes.group(id)?.children;
    return members &&
      (unbundle || (authored && !authoredIds.has(id)) || members.includes(NOT_PLACED_YET))
      ? members
      : [id];
  });
  const focused = st.focusLine ? M.lines.find((row) => row.id === st.focusLine) : undefined;
  const endpoints = new Set(focused ? [focused.from, focused.to] : []);
  const exposed = new Map<string, ViewEnd>();
  for (const id of new Set([...endpoints, ...(st.sel ? [st.sel] : [])])) {
    if (
      id !== NOT_PLACED_YET &&
      !ancestors(st.room).includes(NOT_PLACED_YET) &&
      ancestors(id).includes(NOT_PLACED_YET)
    )
      continue;
    const end = boxes.project(st.room, ancestors(id), children);
    if (end && end.id !== id && (endpoints.has(id) || boxes.group(end.id)?.children.includes(id)))
      exposed.set(id, { id, outside: end.outside });
  }
  viewChildGroups = new Map();
  const single = new Map<string, string>();
  viewChildren = !exposed.size
    ? children
    : children.flatMap((id) => {
        const group = boxes.group(id);
        if (!group) return [id];
        const remaining = group.children.filter((child) => !exposed.has(child));
        if (remaining.length === group.children.length) return [id];
        if (remaining.length === 1) single.set(id, remaining[0]);
        if (remaining.length > 1) viewChildGroups.set(id, remaining);
        return remaining.length > 1 ? [id] : remaining;
      });
  for (const [id, end] of exposed) if (!end.outside) viewChildren.push(id);
  viewOutside = [];
  viewQuietOutside = new Set();
  viewSide = new Map();
  viewGroups = new Map();
  viewEnds = new Map();
  const scopes = new Map<string, { incoming: number; outgoing: number; quietOnly: boolean }>();
  const find = (id: string) => {
    if (!viewEnds.has(id)) {
      const path = ancestors(id);
      const at = path.indexOf(scope);
      const direct = at >= 0 ? exposed.get(path[at + 1]) : undefined;
      const end = exposed.get(id) ?? direct ?? boxes.project(st.room, path, children);
      if (end) viewEnds.set(id, { ...end, id: single.get(end.id) ?? end.id });
    }
    return viewEnds.get(id);
  };
  for (const row of M.lines) {
    const from = find(row.from),
      to = find(row.to);
    if (!from || !to || !crossesBoxes(from, to, row.id === st.focusLine) || from.id === to.id)
      continue;
    const outside = from.outside ? from : to.outside ? to : null;
    if (!outside) continue;
    const tally = scopes.get(outside.id) ?? { incoming: 0, outgoing: 0, quietOnly: true };
    tally.quietOnly &&= quietHere(row, from, to) && row.id !== st.focusLine;
    if (hasHead(row)) {
      if (from.outside) tally.incoming++;
      else tally.outgoing++;
    }
    scopes.set(outside.id, tally);
  }
  const groups = { left: [] as string[], right: [] as string[], bottom: [] as string[] };
  const pinned = new Set<string>();
  for (const [id, { incoming, outgoing, quietOnly }] of scopes) {
    if (id === NOT_PLACED_YET) {
      viewOutside.push(id);
      viewSide.set(id, "bottom");
      continue;
    }
    if (quietOnly) {
      viewQuietOutside.add(id);
      continue;
    }
    const lower = D.viewEdges?.[id] === "bottom" || D.viewEdges?.[ancestors(id)[1]] === "bottom";
    if (lower || endpoints.has(id) || st.sel === id || outsideBoxBadges(id).length) pinned.add(id);
    groups[lower || incoming === outgoing ? "bottom" : incoming > outgoing ? "left" : "right"].push(
      id
    );
  }
  const boundaryGroups = new Map<string, string>();
  for (const side of ["left", "right", "bottom"] as const) {
    const ordered = groups[side].sort((a, b) => nm(a).localeCompare(nm(b)) || a.localeCompare(b));
    const close = (id: string) => {
      viewOutside.push(id);
      viewSide.set(id, side);
    };
    if (unbundle || D.viewGrid?.[st.room]) {
      ordered.forEach(close);
      continue;
    }
    const keep = ordered.length > 4 ? ordered.filter((id) => pinned.has(id)) : [];
    const rest = ordered.filter((id) => !keep.includes(id));
    const width = Math.ceil(rest.length / Math.max(1, 4 - keep.length));
    keep.forEach(close);
    for (let i = 0; i < rest.length; i += width) {
      const members = rest.slice(i, i + width);
      if (members.length === 1) {
        close(members[0]);
        continue;
      }
      const id = `@outside:${side}:${i}`;
      const names = members.map(nm);
      const held =
        names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : names[0];
      viewGroups.set(id, {
        name: D.foldNames
          ? held
          : `${countText(members.length, "connected box", "connected boxes")}`,
        outside: members,
      });
      close(id);
      for (const box of members) boundaryGroups.set(box, id);
    }
  }
  const quietOutside = (
    normalRoomRows() && !st.quiet
      ? [...viewQuietOutside].filter((id) => id === st.sel || authoredIds.has(id))
      : [...viewQuietOutside]
  ).sort((a, b) => nm(a).localeCompare(nm(b)) || a.localeCompare(b));
  const groupedQuiet = authoredIds.has("@quiet")
    ? quietOutside.filter((id) => !authoredIds.has(id))
    : [];
  if (groupedQuiet.length) {
    const names = groupedQuiet.map(nm);
    viewGroups.set("@quiet", {
      name: names.length > 1 ? `${names.slice(0, -1).join(", ")} and ${names.at(-1)}` : names[0],
      outside: groupedQuiet,
    });
    viewOutside.push("@quiet");
    viewSide.set("@quiet", "bottom");
    for (const box of groupedQuiet) {
      boundaryGroups.set(box, "@quiet");
      viewQuietOutside.delete(box);
    }
  }
  for (const id of quietOutside) {
    if (!viewQuietOutside.has(id)) continue;
    viewOutside.push(id);
    viewSide.set(id, "bottom");
  }
  for (const end of viewEnds.values())
    if (end.outside && boundaryGroups.has(end.id)) {
      end.outsideMember = end.id;
      end.id = boundaryGroups.get(end.id)!;
    }
}
function membersOf(id: string) {
  return (
    viewGroups.get(id)?.outside ?? viewChildGroups.get(id) ?? boxViews().group(id)?.children ?? null
  );
}
function rep(id: string): string {
  return viewEnds.get(id)?.id ?? boxViews().project(st.room, ancestors(id))?.id ?? id;
}
interface Bundle {
  from: string;
  to: string;
  lines: FactLine[];
  label: string;
  agent: boolean;
  undirected: boolean;
  frameParts?: Map<string, Set<string>>;
}
interface Pair {
  key: string;
  a: string;
  b: string;
  ab: Bundle | null;
  ba: Bundle | null;
  un: Bundle | null;
}
const bundlesOf = (p: Pair): Bundle[] => [p.ab, p.ba, p.un].filter((b): b is Bundle => !!b);
const pairCount = (p: Pair) => bundlesOf(p).reduce((s, b) => s + b.lines.length, 0);
function pairRowIds(pair: Pair): Set<string> {
  return new Set(bundlesOf(pair).flatMap((bundle) => bundle.lines.map((line) => line.id)));
}
const lineHeads = (p: Pair, tone?: number): Record<string, string> => {
  const head = `url(#arrow${tone === undefined ? "" : `-${tone}`})`;
  return p.un
    ? {}
    : { ...(p.ba ? { "marker-start": head } : {}), ...(p.ab ? { "marker-end": head } : {}) };
};
const lineTones = [
  "#0050a7",
  "#af8f08",
  "#680800",
  "#d76897",
  "#5000bf",
  "#8f60ff",
  "#007048",
  "#875800",
  "#0097d7",
  "#282830",
  "#489f58",
  "#873070",
];
const toneApart: number[][] = (() => {
  const visions: (number[][] | null)[] = [
    null,
    [
      [0.367322, 0.860646, -0.227968],
      [0.280085, 0.672501, 0.047413],
      [-0.01182, 0.04294, 0.968881],
    ],
    [
      [0.152286, 1.052583, -0.204868],
      [0.114503, 0.786281, 0.099216],
      [-0.003882, -0.048116, 1.051998],
    ],
  ];
  const seen = (hex: string, matrix: number[][] | null) => {
    const c = [1, 3, 5]
      .map((i) => parseInt(hex.slice(i, i + 2), 16) / 255)
      .map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
    const rgb = matrix
      ? matrix.map((row) => Math.min(1, Math.max(0, row[0] * c[0] + row[1] * c[1] + row[2] * c[2])))
      : c;
    const xyz = [
      [0.4124564, 0.3575761, 0.1804375],
      [0.2126729, 0.7151522, 0.072175],
      [0.0193339, 0.119192, 0.9503041],
    ].map(
      (row, i) => (row[0] * rgb[0] + row[1] * rgb[1] + row[2] * rgb[2]) / [0.95047, 1, 1.08883][i]
    );
    const f = xyz.map((v) => (v > 216 / 24389 ? Math.cbrt(v) : ((24389 / 27) * v + 16) / 116));
    return [116 * f[1] - 16, 500 * (f[0] - f[1]), 200 * (f[1] - f[2])];
  };
  const labs = lineTones.map((hex) => visions.map((matrix) => seen(hex, matrix)));
  return labs.map((a) =>
    labs.map((b) =>
      Math.min(
        ...a.map((lab, v) =>
          Math.hypot(...lab.map((x, i) => (x - b[v][i]) / [15.35, 13.92, 19.47][i]))
        )
      )
    )
  );
})();
const toneClear = 1.5;
function toneLines(order: string[], routes: Map<string, Point[]>, labels: Map<string, Rect>) {
  const runs = order.map((key) => {
    const points = routes.get(key) ?? [];
    return points.slice(1).map((p, i) => pathBounds(points[i], p));
  });
  const parts = order.map((key, i) => [...runs[i], ...(labels.has(key) ? [labels.get(key)!] : [])]);
  const gap = (a: Rect, b: Rect) =>
    Math.hypot(
      Math.max(0, a.x - b.x - b.w, b.x - a.x - a.w),
      Math.max(0, a.y - b.y - b.h, b.y - a.y - a.h)
    );
  const least = (a: Rect[], b: Rect[]) =>
    Math.min(Infinity, ...a.flatMap((x) => b.map((y) => gap(x, y))));
  const pairs: { a: number; b: number; close: boolean }[] = [];
  for (let a = 0; a < order.length; a++)
    for (let b = a + 1; b < order.length; b++) {
      if (least(runs[a], runs[b]) <= 12) pairs.push({ a, b, close: true });
      else if (least(parts[a], parts[b]) < 90) pairs.push({ a, b, close: false });
    }
  const score = (tones: number[]) => {
    let closeUnder = 0,
      nearUnder = 0,
      closeLeast = Infinity,
      nearLeast = Infinity;
    for (const { a, b, close } of pairs) {
      if (tones[a] < 0 || tones[b] < 0) continue;
      const apart = tones[a] === tones[b] ? 0 : toneApart[tones[a]][tones[b]];
      if (close) {
        closeUnder += apart < toneClear ? 1 : 0;
        closeLeast = Math.min(closeLeast, apart);
      } else {
        nearUnder += apart < toneClear ? 1 : 0;
        nearLeast = Math.min(nearLeast, apart);
      }
    }
    const used = tones.filter((tone) => tone >= 0);
    return [-closeUnder, -nearUnder, new Set(used).size - used.length, closeLeast, nearLeast];
  };
  const better = (x: number[], y: number[]) => {
    for (let i = 0; i < x.length; i++)
      if (x[i] !== y[i] && Math.abs(x[i] - y[i]) > 1e-9) return x[i] > y[i];
    return false;
  };
  const crowd = order.map((_, i) =>
    pairs.reduce((n, p) => n + (p.a === i || p.b === i ? (p.close ? 2 : 1) : 0), 0)
  );
  const tones = order.map(() => -1);
  for (const i of order.map((_, i) => i).sort((x, y) => crowd[y] - crowd[x] || x - y)) {
    let best: number[] | null = null,
      chosen = 0;
    for (let tone = 0; tone < lineTones.length; tone++) {
      tones[i] = tone;
      const s = score(tones);
      if (!best || better(s, best)) {
        best = s;
        chosen = tone;
      }
    }
    tones[i] = chosen;
  }
  let best = score(tones);
  for (let round = 0, improved = true; improved && round < 50; round++) {
    improved = false;
    for (let i = 0; i < tones.length; i++) {
      for (let tone = 0; tone < lineTones.length; tone++) {
        const old = tones[i];
        if (tone === old) continue;
        tones[i] = tone;
        const s = score(tones);
        if (better(s, best)) {
          best = s;
          improved = true;
        } else tones[i] = old;
      }
      for (let j = i + 1; j < tones.length; j++) {
        [tones[i], tones[j]] = [tones[j], tones[i]];
        const s = score(tones);
        if (better(s, best)) {
          best = s;
          improved = true;
        } else [tones[i], tones[j]] = [tones[j], tones[i]];
      }
    }
  }
  return new Map(order.map((key, i) => [key, tones[i]]));
}
const lineKinds = (p: Pair) =>
  [...new Set(bundlesOf(p).flatMap((b) => b.lines.map((l) => l.kind)))].sort().join(" ");
const bundleSay = (b: Bundle, label = b.label) => {
  const ends = b.undirected
    ? `between ${nm(b.from)} and ${nm(b.to)}`
    : `${nm(b.from)} to ${nm(b.to)}`;
  return label ? `${ends}: ${label}` : ends;
};
const pairKey = (x: string, y: string) => (x < y ? `${x}⇄${y}` : `${y}⇄${x}`);
function pairWordsFor(p: Pair, allowOlder = true) {
  const words = D.pairWords?.[`${st.room}|${p.key}`] ?? D.pairWords?.[p.key];
  if (!words) return;
  const visible = normalRoomRows();
  const lines = bundlesOf(p)
    .flatMap((bundle) => bundle.lines)
    .filter((line) => !visible || visible.has(line.id));
  const remaining = new Set(words.rowIds);
  if (lines.length === words.rowIds.length && lines.every((line) => remaining.delete(line.id)))
    return words;
  if (allowOlder && D.phraseCheckedAt && lines.some((line) => words.rowIds.includes(line.id)))
    return words;
}
function lineCheckLabel(p: Pair) {
  if (D.phraseCheckedAt && pairWordsFor(p) && !pairWordsFor(p, false)) {
    return `Not checked since ${D.phraseCheckedAt.slice(0, 12)}`;
  }
  const rows = lineUnchecked(p);
  const commits = [
    ...new Set(rows.flatMap((row) => (row.checkedAt ? [row.checkedAt.slice(0, 12)] : []))),
  ].sort();
  return commits.length ? `Not checked since ${commits.join(", ")}` : uncheckedSay(rows);
}
const pairLabel = (p: Pair) => pairWordsFor(p)?.label.replace("{n}", String(pairCount(p)));
function rowLineWords(p: Pair): string | undefined {
  if (!D.rowLineWords || pairCount(p) !== 1) return;
  const [line] = bundlesOf(p).flatMap((bundle) => bundle.lines);
  if (!line?.kind.startsWith("rows/") || !Array.isArray(line.crosses)) return;
  return (
    line.crosses
      .map((c) => (typeof c === "string" ? c : (c.what ?? "")))
      .filter(Boolean)
      .join("; ") || undefined
  );
}

const intoClosure = (l: FactLine) =>
  D.callKinds?.includes(l.kind) && D.closureKinds?.includes(M.nodes[l.to]?.kind ?? "");
function countKinds(lines: FactLine[]) {
  const kinds = new Map<string, { k: Kind; n: number }>();
  for (const line of lines) {
    const k = kindOf(line);
    const count = kinds.get(k.kind) ?? { k, n: 0 };
    count.n++;
    kinds.set(k.kind, count);
  }
  return [...kinds.values()].sort((a, b) => b.n - a.n || a.k.kind.localeCompare(b.k.kind));
}
function frameKindWords(k: Kind, n: number, parts: number, receiving = false): string {
  const noun = D.viewPartNouns?.[st.room] ?? "part";
  const participants = `${parts === viewChildren.length ? "all " : ""}${countText(parts, noun)}`;
  const plain = `${D.viewKindNames?.[k.kind] ?? plainKind(k)} for {parts}`;
  const phrase = receiving ? plain : (D.viewFrameLabels?.[k.kind] ?? plain);
  return phrase.replace("{parts}", participants).replace("{n}", String(n));
}
const frameReceives = (bundle: { to: string; undirected: boolean }) =>
  !bundle.undirected && bundle.to === st.room;
function bundleLabel(
  lines: FactLine[],
  to: string,
  frameParts?: Map<string, Set<string>>,
  receiving = false
): { text: string; agent: boolean } {
  const cw = D.closureWords?.line;
  if (cw && lines.every(intoClosure))
    return {
      text: lines.length === 1 ? cw.one : cw.many.replace("{n}", String(lines.length)),
      agent: false,
    };
  return {
    text: countKinds(lines)
      .map(({ k, n }) =>
        frameParts?.get(k.kind)?.size
          ? frameKindWords(k, n, frameParts.get(k.kind)!.size, receiving)
          : sayAlone(k, n)
      )
      .join(" · "),
    agent: false,
  };
}

let heldTouch = new Map<string, Map<string, number>>();
let otherKeys = new Set<string>();
const heldKey = (h: { kind: string; why: string; other?: boolean }) =>
  `${h.kind}\u0001${h.why}\u0001${h.other ? 1 : 0}`;
function otherImageWords(short = false) {
  return esc(
    short
      ? (D.otherImageWords?.short ?? "more in other builds")
      : (D.otherImageWords?.summary ?? "more apply in other builds")
  );
}
type Held = Data["held"][number];
function heldGroups(rows: Held[], here?: string) {
  const facts = new Map(D.nodes.map((node) => [node.id, node]));
  const name = (id: string) =>
    M.nodes[id]?.name ?? facts.get(id)?.name ?? (id || "Unnamed endpoint");
  const kinds = new Map<string, { rows: Held[]; reasons: Map<string, number> }>();
  for (const row of rows) {
    const group = kinds.get(row.kind) ?? { rows: [] as Held[], reasons: new Map<string, number>() };
    group.rows.push(row);
    group.reasons.set(row.why, (group.reasons.get(row.why) ?? 0) + 1);
    kinds.set(row.kind, group);
  }
  const kindsByCount = [...kinds].sort((a, b) => b[1].rows.length - a[1].rows.length);
  const heldKinds = kindsByCount.map(([kind, group]) => {
    const boxes = new Map<string, Held[]>();
    for (const row of group.rows) {
      const end =
        (here && M.nodes[row.from] && ancestors(row.from).includes(here) ? row.to : row.from) ||
        row.to ||
        "";
      const box = partnerGroup(end, facts);
      const lines = boxes.get(box) ?? [];
      lines.push(row);
      boxes.set(box, lines);
    }
    const reasons = panelRows(
      [...group.reasons].map(
        ([why, count]) => `<p class="src">${countText(count, "connection")} · ${esc(why)}</p>`
      ),
      "reason"
    );
    const contents = [...boxes]
      .sort((a, b) => b[1].length - a[1].length || name(a[0]).localeCompare(name(b[0])))
      .map(([box, lines]) => {
        const rows = lines.map(
          (row) =>
            `<li>${esc(name(row.from))} → ${esc(name(row.to))}${group.reasons.size > 1 ? ` <span class="src">· ${esc(row.why)}</span>` : ""}</li>`
        );
        return `<li>${panelDetails(`${esc(name(box))} · ${countText(lines.length, "connection")}`, panelList(rows, "connection"), `data-held-box="${esc(box)}"`)}</li>`;
      });
    return `<li>${panelDetails(`${esc(D.heldKindNouns?.[kind]?.many ?? kindWords(kind))}: ${group.rows.length.toLocaleString()}`, reasons + panelList(contents, "box", undefined, "boxes"), `data-held-kind="${esc(kind)}"`)}</li>`;
  });
  return panelList(heldKinds, "kind", here ? 'class="gap"' : "");
}
function countHeld() {
  heldTouch = new Map();
  otherKeys = new Set(D.held.filter((h) => h.other).map(heldKey));
  const add = (box: string, kind: string) => {
    const m = heldTouch.get(box) ?? new Map<string, number>();
    m.set(kind, (m.get(kind) ?? 0) + 1);
    heldTouch.set(box, m);
  };
  for (const h of D.held)
    for (const b of new Set([h.from, h.to].filter((x) => M.nodes[x]).map(rep))) add(b, heldKey(h));
}
function allOutside(id: string): boolean {
  const node = M.nodes[id];
  if (!node) return false;
  return node.children.length
    ? node.children.every(allOutside)
    : (D.outsideKinds?.includes(node.kind) ?? false);
}
function outsideIn(id: string, way: "in" | "out" = "in"): number | null {
  if (!allOutside(id)) return null;
  const inBox = (x: string) => ancestors(x).includes(id);
  return D.held.filter(
    (h) =>
      !h.other && (way === "in" ? inBox(h.from) && !inBox(h.to) : inBox(h.to) && !inBox(h.from))
  ).length;
}
function heldCounts(): string {
  const nO = D.held.filter((h) => h.other).length,
    nM = D.held.length - nO;
  const split = heldSplit();
  if (!D.held.length) return "";
  if (split)
    return `${esc(split)} (${esc(countText(nM, `${heldNoun()} connection`))}) are not drawn: they have not passed their checks on this build${nO ? `; ${nO.toLocaleString()} ${otherImageWords()}` : ""}. See “What is not shown”.`;
  return `${nM.toLocaleString()} more ${esc(heldNoun())}, not shown: not yet checked, or a check found errors${nO ? `; ${nO.toLocaleString()} ${otherImageWords()}` : ""}. See “What is not shown”.`;
}
function heldNoun(): string {
  return D.heldNoun ?? "generated";
}
function heldSplit(): string {
  if (!D.heldKindNouns) return "";
  const counts = new Map<string, number>();
  for (const row of D.held) if (!row.other) counts.set(row.kind, (counts.get(row.kind) ?? 0) + 1);
  return joinNames(
    [...counts]
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .map(([kind, n]) => {
        const noun = D.heldKindNouns?.[kind];
        return noun ? countText(n, noun.one, noun.many) : countKind(kind, n);
      })
  );
}
function heldText(id: string): string {
  const m = heldTouch.get(id);
  if (!m) return "";
  const n = [...m.entries()].reduce((s, [k, x]) => s + (otherKeys.has(k) ? 0 : x), 0);
  if (!n) return "";
  const c = outsideIn(id);
  if (c)
    return `${n.toLocaleString()} more ${heldNoun()}, not shown: ${c.toLocaleString()} come in`;
  return `${n.toLocaleString()} more ${heldNoun()}, not shown`;
}
let quietHidden = new Map<string, number>();
interface HiddenLines {
  count: number;
  others: Map<string, string>;
}
let quietLines = new Map<string, HiddenLines>();
let drawnPairs = new Set<string>();
let drawnEnds = new Set<string>();
let insideCount = new Map<string, number>();
let keptQuiet = new Set<string>();
let keptQuietBoxes = new Set<string>();
function keepOneQuietLine() {
  keptQuiet = new Set();
  keptQuietBoxes = new Set();
  if (st.room !== ROOT || !D.quietKeepOne) return;
  const drawn = new Set<string>();
  const quietBy = new Map<string, Map<string, string[]>>();
  for (const l of M.lines) {
    const from = viewEnds.get(l.from),
      to = viewEnds.get(l.to);
    if (!from || !to || from.id === to.id || !crossesBoxes(from, to, false)) continue;
    if (!quietHere(l, from, to)) {
      drawn.add(from.id);
      drawn.add(to.id);
      continue;
    }
    if (!D.quietTopOnlyKinds?.includes(l.kind)) continue;
    for (const [x, y] of [
      [from.id, to.id],
      [to.id, from.id],
    ]) {
      const byOther = quietBy.get(x) ?? new Map<string, string[]>();
      quietBy.set(x, byOther);
      byOther.set(y, [...(byOther.get(y) ?? []), l.id]);
    }
  }
  for (const [x, byOther] of quietBy) {
    if (drawn.has(x)) continue;
    const [best] = [...byOther].sort(
      (p, q) => q[1].length - p[1].length || p[0].localeCompare(q[0])
    );
    if (!best) continue;
    keptQuietBoxes.add(x);
    for (const id of best[1]) keptQuiet.add(id);
  }
}
const visibleRowsByRoom = new Map<string, Set<string>>();
const normalRoomRows = () => (D.viewVisibleRows ? visibleRowsByRoom.get(st.room) : undefined);
function roomQuietNoun(from: ViewEnd, to: ViewEnd): string | undefined {
  const quiet = st.room === ROOT ? undefined : D.roomQuiet?.[st.room];
  if (!quiet) return undefined;
  const key = (x: string, y: string) => (x < y ? `${x}⇄${y}` : `${y}⇄${x}`);
  const a = from.outsideMember ?? from.id,
    b = to.outsideMember ?? to.id;
  return (
    quiet[key(a, b)] ??
    (from.outside === to.outside
      ? undefined
      : quiet[key(from.outside ? a : st.room, to.outside ? b : st.room)])
  );
}
function quietHere(l: FactLine, from: ViewEnd, to: ViewEnd): boolean {
  const visible = normalRoomRows();
  if (visible) return !visible.has(l.id);
  if (keptQuiet.has(l.id)) return false;
  if (roomQuietNoun(from, to) !== undefined) return true;
  if (!kindOf(l).quiet) return false;
  return !(
    st.room !== ROOT &&
    D.quietTopOnlyKinds?.includes(l.kind) &&
    (!from.outside || !to.outside)
  );
}
function quietInView(line: FactLine): boolean {
  const from = viewEnds.get(line.from),
    to = viewEnds.get(line.to);
  return from && to ? quietHere(line, from, to) : !!kindOf(line).quiet;
}
function computePairs(quietEnabled = st.quiet, promote = true): Pair[] {
  const by = new Map<string, Bundle>();
  insideCount = new Map();
  quietHidden = new Map();
  quietLines = new Map();
  drawnEnds = new Set();
  drawnPairs = new Set();
  keepOneQuietLine();
  type DrawnRow = {
    row: FactLine;
    from: ViewEnd;
    to: ViewEnd;
    kind: string;
    directed: boolean;
    repeated?: Set<string>;
  };
  const rows: DrawnRow[] = [];
  const neighbours = new Map<string, Set<string>>();
  const inside = new Set(viewChildren);
  for (const l of M.lines) {
    const from = viewEnds.get(l.from),
      to = viewEnds.get(l.to);
    if (!from || !to || !crossesBoxes(from, to, l.id === st.focusLine)) continue;
    const k = kindOf(l);
    const a = from.id,
      b = to.id;
    if (a === b) {
      insideCount.set(a, (insideCount.get(a) ?? 0) + 1);
      continue;
    }
    const quiet = quietHere(l, from, to) && l.id !== st.focusLine;
    if (quiet) {
      const what = roomQuietNoun(from, to) ?? D.quietCountLine?.kinds?.[k.kind];
      for (const [id, other] of [
        [a, b],
        [b, a],
      ]) {
        const hidden = quietLines.get(id) ?? { count: 0, others: new Map() };
        hidden.count++;
        if (what !== undefined && !hidden.others.has(other)) hidden.others.set(other, what);
        quietLines.set(id, hidden);
      }
      if (!quietEnabled) {
        quietHidden.set(plainKind(k), (quietHidden.get(plainKind(k)) ?? 0) + 1);
        continue;
      }
    }
    const directed = hasHead(l);
    if (!quiet) {
      drawnEnds.add(a);
      drawnEnds.add(b);
      drawnPairs.add(`${a}|${b}`);
      drawnPairs.add(`${b}|${a}`);
    }
    const item: DrawnRow = { row: l, from, to, kind: k.kind, directed };
    rows.push(item);
    if (
      !promote ||
      st.room === ROOT ||
      l.id === st.focusLine ||
      from.outside === to.outside ||
      (quiet && normalRoomRows())
    )
      continue;
    const member = from.outside ? to : from;
    const neighbour = from.outside ? from : to;
    if (!inside.has(member.id)) continue;
    const key = JSON.stringify([
      neighbour.outsideMember ?? neighbour.id,
      k.kind,
      directed ? (from.outside ? "in" : "out") : "either",
    ]);
    const repeated = neighbours.get(key) ?? new Set<string>();
    repeated.add(member.id);
    neighbours.set(key, repeated);
    item.repeated = repeated;
  }
  for (const { row, from, to, kind, directed, repeated } of rows) {
    const lift = repeated && repeated.size >= 2 && repeated.size > inside.size / 2;
    const a = lift && !from.outside ? st.room : from.id;
    const b = lift && !to.outside ? st.room : to.id;
    const undirected = !directed;
    const [fa, fb] = undirected && b < a ? [b, a] : [a, b];
    const key = `${fa}${undirected ? "—" : "→"}${fb}`;
    const bundle = by.get(key) ?? {
      from: fa,
      to: fb,
      lines: [],
      label: "",
      agent: false,
      undirected,
    };
    bundle.lines.push(row);
    if (lift) {
      bundle.frameParts ??= new Map();
      const frameParts = bundle.frameParts;
      const participants = frameParts.get(kind) ?? new Set<string>();
      participants.add(from.outside ? to.id : from.id);
      frameParts.set(kind, participants);
    }
    by.set(key, bundle);
  }
  countHeld();
  const pairs = new Map<string, Pair>();
  for (const bd of by.values()) {
    Object.assign(
      bd,
      (({ text, agent }) => ({ label: text, agent }))(
        bundleLabel(bd.lines, bd.to, bd.frameParts, frameReceives(bd))
      )
    );
    const key = pairKey(bd.from, bd.to);
    const p = pairs.get(key) ?? { key, a: bd.from, b: bd.to, ab: null, ba: null, un: null };
    if (bd.undirected) p.un = bd;
    else if (bd.from === p.a) p.ab = bd;
    else p.ba = bd;
    pairs.set(key, p);
  }
  return [...pairs.values()];
}

const markText = { added: "Added", removed: "Removed", changed: "Changed" };
function pairAccessibleLabel(p: Pair, mark: keyof typeof markText | null | undefined) {
  const words = pairLabel(p);
  const labels = bundlesOf(p).map((bundle) => bundleSay(bundle, words ? "" : undefined));
  if (words) labels.push(words);
  if (mark) labels.unshift(markText[mark]);
  const checkLabel = lineCheckLabel(p);
  if (checkLabel) labels.unshift(checkLabel);
  return labels.join("; ");
}
interface BoxBadge {
  words: string;
  hidden?: HiddenLines;
  shown?: boolean;
  detail?: string;
  description?: boolean;
}
function hiddenLineBadge(id: string): BoxBadge | null {
  const hidden = st.quiet ? undefined : quietLines.get(id);
  if (!hidden) return null;
  const more =
    D.quietCountLine && st.room !== ROOT
      ? [...hidden.others].filter(([other]) => !drawnPairs.has(`${id}|${other}`))
      : [];
  if (more.length) {
    const byNoun = new Map<string, number>();
    for (const [, noun] of more) byNoun.set(noun, (byNoun.get(noun) ?? 0) + 1);
    const what = [...byNoun]
      .sort((p, q) => q[1] - p[1] || p[0].localeCompare(q[0]))
      .map(([noun]) => noun);
    const listed = what.length > 3 ? [...what.slice(0, 3), `${what.length - 3} more`] : what;
    const list =
      listed.length > 1 ? `${listed.slice(0, -1).join(", ")} and ${listed.at(-1)}` : listed[0];
    const phrase = more.length === 1 ? D.quietCountLine!.one : D.quietCountLine!.many;
    return {
      words: phrase.replace("{n}", more.length.toLocaleString()).replace("{what}", list),
      hidden,
      shown: true,
    };
  }
  return { words: `${countText(hidden.count, "quiet line")} hidden`, hidden };
}
function viewMark(
  id: string,
  grid = false
): { change: keyof typeof markText; words: string } | undefined {
  const mark = (grid ? comparison?.boxMark(id, true) : null) ?? drawingHooks.boxMark(id);
  if (mark) return { change: mark, words: comparison?.boxMarkText(id, grid) ?? markText[mark] };
  if (
    comparison &&
    comparison.picture !== "wanted" &&
    membersOf(id)?.some((member) => viewMark(member, grid))
  ) {
    return { change: "changed", words: "Changes inside" };
  }
}
function boxLine(id: string): string | undefined {
  const counts = D.boxChildCounts?.[id];
  if (!counts) return D.boxLines?.[id];
  const children = M.nodes[id]?.children ?? [];
  return countText(
    children.filter((child) => counts.kinds.includes(M.nodes[child]?.kind)).length,
    counts.one,
    counts.many
  );
}
function badgeLines(id: string, open: boolean): BoxBadge[] {
  const badges: BoxBadge[] = [];
  const hidden = hiddenLineBadge(id);
  if (hidden) badges.push(hidden);
  const quietOnlyCount =
    !open && normalRoomRows() && !drawnEnds.has(id) ? quietLines.get(id)?.count : undefined;
  if (quietOnlyCount) badges.push({ words: countText(quietOnlyCount, "quiet line") });
  const ownLine = open ? undefined : boxLine(id);
  if (ownLine) badges.push({ words: ownLine });
  const quietOnly =
    viewQuietOutside.has(id) ||
    id === "@quiet" ||
    (st.room === ROOT &&
      !!D.quietTopOnlyKinds?.length &&
      !st.quiet &&
      quietLines.has(id) &&
      !drawnEnds.has(id));
  if (!open && quietOnly && D.quietOnlyBoxLine && !hidden?.shown)
    badges.push({ words: D.quietOnlyBoxLine });
  else if (!open && !st.quiet && keptQuietBoxes.has(id) && quietLines.has(id) && D.quietKeptBoxLine)
    badges.push({ words: D.quietKeptBoxLine.replace("{n}", String(quietLines.get(id)!.count)) });
  return badges.concat(drawingHooks.boxBadges(id, open).map((words) => ({ words })));
}

function boxTitle(v: ViewNode, open: boolean): string {
  const mark = open ? "▾ " : v.children.length ? "▸ " : "";
  const name = v.name;
  if (name.includes("/") && !name.includes(" ") && !name.includes("::")) {
    const i = name.lastIndexOf("/");
    return (
      mark + (i > 0 ? `${name.slice(i + 1)} — ${name.slice(0, i)}` : short(name.slice(i + 1), 56))
    );
  }
  return mark + short(name, 56);
}
const nameSets = new WeakMap<object, Set<string>>();
function namesOf(V: ViewModel): Set<string> {
  let s = nameSets.get(V);
  if (!s) {
    s = new Set(Object.values(V.nodes).map((x) => x.name));
    nameSets.set(V, s);
  }
  return s;
}
function titleCandidates(
  v: ViewNode,
  title: string,
  oldRule = false,
  names: Set<string> = namesOf(M)
): string[] {
  const mark = title.match(/^[▾▸] /)?.[0] ?? "";
  const name = title.slice(mark.length);
  const out = [title];
  const i = oldRule ? name.indexOf(":") : name.indexOf(": ");
  if ((oldRule || v.division) && i > 0) out.push(mark + name.slice(0, i));
  const keepStart = oldRule || v.division || name.includes(" — ");
  for (let k = name.length - 2; k >= 10; k -= 2)
    out.push(
      mark + (keepStart ? `${name.slice(0, k).trimEnd()}…` : `…${name.slice(-(k - 1)).trimStart()}`)
    );
  if (oldRule) return out;
  const readsAsOther = (c: string) =>
    c
      .replace(/^[▾▸] /, "")
      .split("…")
      .map((s) => s.trim())
      .filter(Boolean)
      .some((s) => s !== v.name && names.has(s));
  return out.filter((c, j) => j === 0 || !readsAsOther(c));
}
function boxGap(v: ViewNode): string {
  const g: string[] = [];
  const h = heldText(v.id);
  if (h) g.push(h);
  if (v.unresolved) g.push(`${v.unresolved} call${v.unresolved === 1 ? "" : "s"} not resolved`);
  if (v.empty?.length) g.push(`takes nothing here: ${v.empty.join(", ")}`);
  return g.join(" · ");
}
const claimCache = new Map<string, string>();
function claimText(v: ViewNode): string {
  if (!v.claims) return "";
  const key = `${st.view}|${v.id}`;
  if (claimCache.has(key)) return claimCache.get(key)!;
  const kind = v.claims.kind;
  const passed = D.kinds.some((k) => k.kind === kind && k.passed);
  let text = "";
  if (!passed) text = `inside by this grouping only: “${v.claims.says}” is not checked yet`;
  else {
    const rows = M.lines.filter((l) => l.kind === kind);
    const sourceKinds = new Set(rows.map((l) => M.nodes[l.from]?.kind).filter(Boolean));
    const inside = (id: string) => ancestors(id).includes(v.id);
    const placed = Object.values(M.nodes).filter(
      (n) => !n.division && inside(n.id) && M.nodes[n.parent!]?.division && sourceKinds.has(n.kind)
    );
    const linked = new Set(rows.filter((l) => inside(l.to)).map((l) => l.from));
    const missing = placed.filter((n) => !linked.has(n.id));
    text = missing.length
      ? `${missing.length} of ${placed.length} pieces here have no “${v.claims.says}” line`
      : "";
  }
  claimCache.set(key, text);
  return text;
}

const SVGNS = "http://www.w3.org/2000/svg";
function el(tag: string, attrs: Record<string, string | number>, parent: Element, text?: string) {
  const e = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, String(v));
  if (text !== undefined) e.textContent = text;
  parent.appendChild(e);
  return e;
}

function drawBoxBadge(
  parent: Element,
  id: string,
  badge: BoxBadge,
  x: number,
  y: number,
  lines = [badge.words],
  size = 11
) {
  const text = el(
    "text",
    {
      x,
      y,
      style: `font-size:${size}px`,
      class: badge.hidden ? "sub show-hidden" : badge.description ? "sub description" : "sub",
    },
    parent
  );
  drawWrappedText(text, badge.words, lines, x, 15);
  if (badge.detail) el("title", {}, text, badge.detail);
  if (!badge.hidden) return;
  text.setAttribute("data-show-hidden", "");
  text.setAttribute("role", "button");
  text.setAttribute("tabindex", "0");
  text.setAttribute("aria-label", `Show ${countText(badge.hidden.count, "quiet line")}`);
  const show = (event: Event) => {
    event.preventDefault();
    event.stopPropagation();
    showHiddenLines(id);
  };
  text.addEventListener("click", show);
  text.addEventListener("keydown", (event) => {
    if (event.key === "Enter" || event.key === " ") show(event);
  });
}

let lastPairs: Pair[] = [];
let omittedPairs: Pair[] = [];
let rendering: Promise<void> = Promise.resolve();
let renderRequest = 0;
const compactRoomWidth = window.matchMedia("(min-width: 721px) and (max-width: 1399px)");
const phoneWidth = window.matchMedia("(max-width: 600px)");
let fitPhoneDiagram: (() => void) | undefined;
let compactPanelRoom: string | undefined;
let compactPanelSelection: string | null = null;

function setPanelOpen(open: boolean) {
  const button = $("panel-toggle");
  document.querySelector("main")?.classList.toggle("panel-closed", !open);
  button.textContent = phoneWidth.matches ? (open ? "↓" : "↑") : open ? "›" : "‹";
  button.title = open ? "Hide side panel" : "Show side panel";
  if (!phoneWidth.matches) button.setAttribute("aria-label", "Toggle side panel");
  button.setAttribute("aria-expanded", String(open));
}

function updatePhonePanelTitle() {
  if (!phoneWidth.matches) return;
  const name = $("panel").querySelector("h2")?.textContent?.trim() || viewName(st.room);
  const title = st.stack ? name.charAt(0).toUpperCase() + name.slice(1) : name;
  const button = $("panel-toggle");
  button.dataset.title = title;
  button.setAttribute("aria-label", `Details: ${title}`);
}

function syncRoomPanel() {
  const room = phoneWidth.matches
    ? `phone:${st.stack ? "overview" : "room"}:${st.view}:${st.room}`
    : !st.stack && compactRoomWidth.matches
      ? `${st.view}:${st.room}`
      : undefined;
  const selection = st.focusLine ?? st.focus ?? (st.sel === st.room ? null : st.sel);
  if (room !== compactPanelRoom) {
    if (phoneWidth.matches) fitPhoneDiagram?.();
    setPanelOpen(room === undefined || selection !== null);
  } else if (room !== undefined && selection !== null && selection !== compactPanelSelection) {
    setPanelOpen(true);
  }
  compactPanelRoom = room;
  compactPanelSelection = selection;
  if (phoneWidth.matches) {
    const note = $("phone-unchecked-key");
    note.hidden = !uncheckedDrawn().length;
  }
}
const viewLayouts = new WeakMap<ViewModel, Map<string, ReturnType<typeof layoutView>>>();
const viewScroll = new WeakMap<ViewModel, Map<string | null, number>>();
let drawnView: { model: ViewModel; room: string | null } | null = null;
type FormReason = {
  normalLines: number;
  normalSpacing: boolean | null;
  acceptedRoomFallback?: string;
};
const selectionDecisions = new WeakMap<ViewModel, Map<string, FormReason>>();
let selectionLimit = 12;
const defaultReferenceArea = { width: 900, height: 682 };
let helpYield = 0;
function noticeHeight() {
  const notice = document.getElementById("picture-notice");
  return notice && !notice.hidden ? notice.offsetHeight : 0;
}
function noticeShift() {
  return noticeHeight() ? noticeHeight() - helpYield : 0;
}
let selectionForm = false;
let selectionGroups: Pair[] = [];

function layoutViewport() {
  const intro = $("intro");
  const style = getComputedStyle(intro);
  const summary = intro.querySelector<HTMLElement>(".help-summary")!;
  const hintHeight =
    parseFloat(getComputedStyle(summary).lineHeight) +
    [style.paddingTop, style.paddingBottom, style.borderTopWidth, style.borderBottomWidth].reduce(
      (sum, value) => sum + parseFloat(value),
      0
    );
  const stageHeight = $("stage").getBoundingClientRect().height + noticeHeight();
  const pathHeight = $("viewpath").getBoundingClientRect().height;
  return {
    width: $("stage").clientWidth,
    height: Math.max(1, Math.round(stageHeight - pathHeight - hintHeight)),
  };
}

function syncPinnedFrame() {
  const pin = $("pinned-frame");
  pin.hidden = $("canvas").scrollTop <= Number(pin.dataset.frameTop ?? Infinity);
}
function render(raiseError = false) {
  syncRoomPanel();
  const request = ++renderRequest;
  const draw = rendering.then(() => {
    if (request === renderRequest) return doRender(request);
  });
  rendering = draw.catch((error) => console.error(error));
  return raiseError ? draw : rendering;
}

function visibleTitle(id: string, name = nm(id)) {
  const openable = !M.nodes[id] || M.nodes[id].children.length > 0;
  return `${openable ? "▸ " : ""}${name}`;
}
const cardFont = (id: string) =>
  M.nodes[id] && groupNameFromAgent(M.nodes[id]) ? FONT_B_AGENT : FONT_B;
function selectionNameParts(name: string) {
  const text = name.trim().replace(/\s+/g, " ");
  const qualified = text.includes("::") || (!text.includes(" ") && text.includes("/"));
  return (qualified ? text.match(/.+?(?:::|\/|$)/g) : text.match(/\S+\s*/g)) ?? [text];
}
function wrapSelectionName(parts: string[], width: number, font: string) {
  const lines: string[] = [];
  let line = "";
  for (const part of parts) {
    if (line && textW((line + part).trimEnd(), font) > width) {
      lines.push(line.trimEnd());
      line = "";
    }
    line += line ? part : part.trimStart();
  }
  if (line) lines.push(line.trimEnd());
  return lines;
}
function cardDescription(id: string) {
  const node = M.nodes[id];
  if (!node) return "";
  return node.division
    ? node.usedFor || node.note || ""
    : (D.nodeNotes?.[node.id] ?? D.nodeWords?.[node.kind] ?? node.kind.replaceAll("-", " "));
}
function visibleCardBadges(id: string) {
  const summary = outsideBoxBadges(id);
  return badgeLines(id, false).filter(
    (badge) => (!badge.hidden || badge.shown) && badge.words !== summary[0]
  );
}
function twoLines(text: string, font: string): number {
  let low = Math.min(100, textW(text, font)),
    high = textW(text, font);
  while (low < high) {
    const mid = Math.floor((low + high) / 2);
    if (viewWords(text, mid, font).length > 2) low = mid + 1;
    else high = mid;
  }
  return low;
}
interface LabelRow {
  words: string;
  kind?: string;
  parts?: number;
  more?: number;
  agent?: boolean;
}
function visibleEdgeLabel(pair: Pair, short = false, limit = 2): LabelRow[] {
  const bundles = bundlesOf(pair);
  const kinds = countKinds(bundles.flatMap((bundle) => bundle.lines));
  const given = kinds.length > 1 ? pairLabel(pair) : undefined;
  if (given) return [{ words: given, agent: !!D.pairWordsByAgent }];
  const promoted = new Map<string, Set<string>>();
  for (const bundle of bundles)
    for (const [kind, children] of bundle.frameParts ?? []) {
      const all = promoted.get(kind) ?? new Set<string>();
      for (const child of children) all.add(child);
      promoted.set(kind, all);
    }
  const last = (kind: string) => (D.labelLastKinds?.indexOf(kind) ?? -1) + 1;
  kinds.sort(
    (a, b) =>
      last(a.k.kind) - last(b.k.kind) ||
      Number(promoted.has(b.k.kind)) - Number(promoted.has(a.k.kind))
  );
  const shown = kinds.length === limit + 1 ? kinds.length : limit;
  const rows: LabelRow[] = kinds.slice(0, shown).map(({ k, n }) => {
    const kind = k.kind;
    const wordsForPair = kinds.length === 1 ? pairLabel(pair) : undefined;
    if (wordsForPair) return { kind, words: wordsForPair, agent: !!D.pairWordsByAgent };
    const rowWords = kinds.length === 1 ? rowLineWords(pair) : undefined;
    if (rowWords) return { kind, words: rowWords };
    const compact = D.viewKindNames?.[kind] ?? plainKind(k);
    const parts = promoted.get(kind)?.size;
    if (parts)
      return {
        kind,
        parts,
        words: frameKindWords(
          k,
          n,
          parts,
          bundles.some((bundle) => bundle.frameParts?.has(kind) && frameReceives(bundle))
        ),
      };
    const closure = D.closureWords?.line;
    const full =
      closure && bundles.every((bundle) => bundle.lines.every(intoClosure))
        ? n === 1
          ? closure.one
          : closure.many.replace("{n}", String(n))
        : sayAlone(k, n);
    const words = kinds.length === 1 && !short ? full.replace(/ ×[\d,]+$/, "") : compact;
    return { kind, words };
  });
  const hidden = kinds.slice(shown);
  if (hidden.length)
    rows.push({
      more: hidden.length,
      words: `and ${hidden.length} more: ${hidden.map(({ k }) => D.viewKindNames?.[k.kind] ?? plainKind(k)).join(", ")}`,
    });
  return rows;
}
function labelText(rows: LabelRow[], width = Infinity) {
  const wrapped = rows.map((row) => ({ ...row, lines: viewWords(row.words, width, FONT_L) }));
  const lineHeight = 16;
  return {
    rows: wrapped,
    w: Math.max(...wrapped.flatMap((row) => row.lines.map((line) => textW(line, FONT_L)))) + 10,
    h: wrapped.reduce((height, row) => height + row.lines.length * lineHeight, 5),
    lineHeight,
  };
}

const quietFrameGap = 48;
function positionQuietBoxes(
  picture: Awaited<ReturnType<typeof layoutView>>,
  quiet: { id: string; w: number; h: number }[],
  width: number,
  reserved?: Rect[]
) {
  if (!quiet.length) return picture;
  const widest = Math.max(...quiet.map((card) => card.w));
  const gap = reserved ? Math.min(32, Math.floor((width - widest) / 2)) : 12;
  const top = picture.frame
    ? picture.frame.y + picture.frame.h + quietFrameGap + (reserved ? 128 : 0)
    : gap;
  const reservedBottom = Math.max(0, ...(reserved ?? []).map((rect) => rect.y + rect.h));
  const cards = new Map(picture.cards);
  const occupied = [
    ...cards.values(),
    ...[...picture.routes.values()].flatMap((points) =>
      points.slice(1).map((point, i) => pathBounds(points[i], point))
    ),
  ];
  let height = picture.height;
  for (const { id, w, h } of quiet) {
    const left = [gap, width - w - gap, ...occupied.map((rect) => rect.x + rect.w + gap)].sort(
      (a, b) => a - b
    );
    const tops = [top, ...occupied.map((rect) => rect.y + rect.h + gap)].sort((a, b) => a - b);
    let slot: Rect | undefined;
    for (const y of tops) {
      if (y < top || y + h + gap > height) continue;
      for (const x of left) {
        if (x < gap || x + w + gap > width) continue;
        const candidate = { x, y, w, h };
        if (
          occupied.some((rect) => touches(candidate, rect, 8)) ||
          reserved?.some((rect) => touches(candidate, rect, 3))
        )
          continue;
        slot = candidate;
        break;
      }
      if (slot) break;
    }
    const rect = slot ?? { x: gap, y: Math.max(top, height + gap, reservedBottom + gap), w, h };
    cards.set(id, rect);
    occupied.push(rect);
    height = Math.max(height, rect.y + rect.h + gap);
  }
  return { ...picture, cards, height };
}

function computeStackEdges(): { topEdges: StackEdge[]; pieceEdges: StackEdge[] } {
  if (cachedStackEdges && cachedStackEdges.view === st.view) return cachedStackEdges.data;
  const saveRoom = st.room,
    saveQuiet = st.quiet;
  st.room = ROOT;
  st.quiet = false;
  visibleTree();
  const rootPairs = computePairs(false);
  st.room = saveRoom;
  st.quiet = saveQuiet;
  visibleTree();

  const topEdges: StackEdge[] = rootPairs.map((p) => {
    const lbl = pairLabel(p) ?? bundlesOf(p)[0]?.label ?? "";
    const undirected = !!(p.un && !p.ab && !p.ba);
    return {
      key: p.key,
      from: p.ab || !p.ba ? p.a : p.b,
      to: p.ab || !p.ba ? p.b : p.a,
      bi: !!(p.ab && p.ba),
      un: undirected,
      label: lbl,
      agentLabel: !!(D.pairWordsByAgent && pairWordsFor(p)),
    };
  });

  const pieceDirs = new Map<
    string,
    { a: string; b: string; ab: boolean; ba: boolean; un: boolean; partId: string }
  >();
  for (const l of M.lines) {
    if (kindOf(l).quiet) continue;
    const af = ancestors(l.from),
      at = ancestors(l.to);
    const p1 = af[1],
      p2 = at[1],
      c1 = af[2],
      c2 = at[2];
    if (p1 && p1 === p2 && c1 && c2 && c1 !== c2) {
      const [a, b] = c1 < c2 ? [c1, c2] : [c2, c1];
      const key = p1 + "|" + a + "⇄" + b;
      const e = pieceDirs.get(key) ?? { a, b, ab: false, ba: false, un: false, partId: p1 };
      if (!hasHead(l)) e.un = true;
      else if (c1 === a) e.ab = true;
      else e.ba = true;
      pieceDirs.set(key, e);
    }
  }
  const pieceEdges: StackEdge[] = [...pieceDirs.values()].map((e) => ({
    from: e.ab || !e.ba ? e.a : e.b,
    to: e.ab || !e.ba ? e.b : e.a,
    bi: e.ab && e.ba,
    un: e.un && !e.ab && !e.ba,
    partId: e.partId,
  }));
  const res = { topEdges, pieceEdges };
  cachedStackEdges = { view: st.view, data: res };
  return res;
}
function stackCtx(): StackContext {
  const { topEdges, pieceEdges } = computeStackEdges();
  const preTop =
    D.precomputedLayouts?.[`${st.view}|${ROOT}`] ??
    runtimePrecomputed.get(`${st.view}|${ROOT}`) ??
    null;
  const topLayout: TopLayoutData | null = preTop
    ? { width: preTop.width, height: preTop.height, cards: preTop.cards, routes: preTop.routes }
    : null;
  return {
    model: M,
    systemName: D.system,
    commitShort: D.repo?.short ?? (D.commit ?? "").slice(0, 12),
    viewGrid: D.viewGrid,
    stackSlots: D.stackSlots,
    sourceFileCount: D.sourceFileCount ?? 0,
    outsideKinds: D.outsideKinds ?? [],
    topEdges,
    pieceEdges,
    topLayout,
  };
}
function stackCallbacks() {
  return {
    onOpenRoom: (roomId: string, selId: string | null, morph?: StackMorphSnapshot | null) => {
      const wasStack = st.stack;
      armHoverGate(wasStack ? 540 : 320);
      st.stack = false;
      st.room = roomId;
      st.sel = selId;
      st.focus = st.focusLine = null;
      st.open = new Set([ROOT, ...boxViews().path(roomId)]);
      lastFlatDepth = Math.max(0, boxViews().path(roomId).length - 1);
      commit();
      void render().then(() => {
        if (wasStack) runTurnToFlatMorph($("canvas"), $("stack-rail"), morph);
        requestAnimationFrame(() => showPanel());
      });
    },
    onReturnToStack: () => returnToStack(),
    onGoUpTo: (roomId: string) => {
      const oldDepth = Math.max(0, boxViews().path(st.room).length - 1);
      const newDepth = Math.max(0, boxViews().path(roomId).length - 1);
      void goToRoom(roomId, null).then(() => {
        if (newDepth < oldDepth) animateDepthStep($("stage"), "up");
      });
    },
    getNodeDescription: (id: string) => cardDescription(id) ?? "",
    isAgentName: (node: ViewNode) => groupNameFromAgent(node),
    isHoverGated: () => isHoverGated(),
  };
}
function returnToStack() {
  if (st.stack) return;
  armHoverGate(520);
  const fromRect = $("canvas").getBoundingClientRect();
  const svgEl = $("svg") as unknown as SVGSVGElement;
  const clone = svgEl.childNodes.length ? (svgEl.cloneNode(true) as SVGSVGElement) : null;
  const targetLevel = Math.min(3, Math.max(0, lastFlatDepth));
  st.stack = true;
  st.room = entryRoom();
  st.sel = null;
  st.focus = st.focusLine = null;
  commit();
  void render().then(() => {
    showPanel();
    runTurnToStackMorph($("stack-stage"), clone, fromRect, targetLevel);
  });
}
function syncModeChrome() {
  const mainEl = document.querySelector("main")!;
  const mode = st.stack ? "stack" : "flat";
  mainEl.dataset.mode = mode;
  document.body.dataset.mode = mode;
  $("stack-stage").hidden = !st.stack;
  $("stage").hidden = st.stack;
  $("stack-rail").hidden = st.stack;
  $("top-path").hidden = st.stack;
  $("collapse").textContent = st.stack ? "Top view" : "3D Stack";
  $("collapse").title = st.stack
    ? "Open the flat Top view diagram"
    : "Return to the 3D stack overview";
}

async function doRender(request: number, fillGridEdges = true): Promise<void> {
  syncModeChrome();
  if (st.stack) {
    railHandle = null;
    lastPairs = [];
    omittedPairs = [];
    selectionForm = false;
    selectionGroups = [];
    if (renderedStackView !== st.view) {
      renderFullStack($("stack-stage"), stackCtx(), stackCallbacks());
      renderedStackView = st.view;
    }
    (window as any).__check = {
      faults: [],
      boxes: 0,
      lines: 0,
      over: [],
      moved: null,
      at: performance.now(),
      mode: "stack",
    };
    return;
  }
  railHandle = renderStackRail(
    $("stack-rail"),
    stackCtx(),
    boxViews().path(st.room),
    st.sel,
    stackCallbacks()
  );
  visibleTree();
  const grid = D.viewGrid?.[st.room];
  const authoredIds = new Set(grid?.flat().filter(Boolean));
  const canCacheDom =
    !st.edit && !st.focusLine && !st.quiet && (!comparison || comparison.picture === "wanted");
  const accepted =
    !st.edit &&
    !st.focusLine &&
    (!comparison || comparison.picture === "wanted") &&
    !loaded.has(st.view) &&
    ![...edited].some((id) => id.startsWith(`${st.view}|`)) &&
    D.acceptedRooms?.grouping === curDiv().division
      ? D.acceptedRooms?.rooms[st.room]
      : undefined;
  const fixedGrid = grid || accepted;
  const domKey = `${st.view}|${st.room}`;
  if (canCacheDom && flatSvgCache.has(domKey)) {
    const cached = flatSvgCache.get(domKey)!;
    const curSvg = document.querySelector<SVGSVGElement>("#svg")!;
    if (curSvg !== cached.svg) curSvg.replaceWith(cached.svg);
    lastPairs = cached.lastPairs;
    omittedPairs = cached.omittedPairs;
    uncheckedByLine = cached.unchecked;
    selectionForm = false;
    const note = $("selection-note");
    note.replaceChildren(...cached.overflow);
    note.hidden = !cached.overflow.length;
    for (const n of cached.svg.querySelectorAll("g.node.sel")) n.classList.remove("sel");
    if (st.sel)
      cached.svg.querySelector(`g.node[data-id="${CSS.escape(st.sel)}"]`)?.classList.add("sel");
    for (const e of cached.svg.querySelectorAll("g.edge.focus")) e.classList.remove("focus");
    if (st.focus)
      cached.svg.querySelector(`g.edge[data-id="${CSS.escape(st.focus)}"]`)?.classList.add("focus");
    traced.hover = traced.focus = null;
    retrace(cached.svg);
    showViewPath();
    refreshSearch();
    updateBar();
    (window as any).__check = { ...cached.check, at: performance.now(), cached: "dom" };
    return;
  }
  const preKey = domKey;
  const cachedLayout = canCacheDom
    ? (D.precomputedLayouts?.[preKey] ?? runtimePrecomputed.get(preKey))
    : undefined;
  const pre = !!accepted === !!cachedLayout?.acceptedRoomQuiet ? cachedLayout : undefined;
  setUncheckedByLine(uncheckedDrawn().length ? computePairs(true) : []);
  const allPairs = computePairs(false);
  const layoutPairs = allPairs.filter(
    (pair) => pair.a !== NOT_PLACED_YET && pair.b !== NOT_PLACED_YET
  );
  const room = st.room === ROOT ? null : st.room;
  const canvas = $("canvas"),
    svg = newFlatSvg();
  showViewPath();
  const note = $("selection-note");
  const { width: canvasWidth, height: canvasHeight } = layoutViewport();
  if (!canvasWidth || !canvasHeight) return;
  const { width: referenceWidth, height: referenceHeight } =
    D.viewReferenceAreas?.[st.room] ?? D.referenceArea ?? defaultReferenceArea;
  const model = M;
  let decisions = selectionDecisions.get(model);
  if (!decisions) {
    decisions = new Map();
    selectionDecisions.set(model, decisions);
  }
  const decisionKey = JSON.stringify([room, st.focusLine]);
  const remembered = st.edit || fixedGrid ? undefined : decisions.get(decisionKey);
  const reason =
    remembered ??
    (layoutPairs.length > selectionLimit
      ? { normalLines: layoutPairs.length, normalSpacing: null }
      : undefined);
  if (
    !fixedGrid &&
    !st.edit &&
    reason &&
    (reason.normalLines > selectionLimit || reason.normalSpacing)
  ) {
    decisions.set(decisionKey, reason);
    return renderSelection(reason);
  }
  const measuring = !fixedGrid && !st.edit && !remembered;
  let pairs = layoutPairs;
  const shownPairs = st.quiet ? computePairs(true) : allPairs;
  if (!fixedGrid && !st.edit && st.quiet && normalRoomRows()) {
    const normalLines = shownPairs.filter(
      (pair) => pair.a !== NOT_PLACED_YET && pair.b !== NOT_PLACED_YET
    ).length;
    if (normalLines > selectionLimit) return renderSelection({ normalLines, normalSpacing: null });
  }
  const targetCanvasW = D.referenceArea ? 1220 : canvasWidth;
  const targetCanvasH = D.referenceArea ? 882 : canvasHeight;
  const displayWidth = Math.min(targetCanvasW, referenceWidth);
  const displayHeight = Math.min(targetCanvasH, referenceHeight);
  let width = accepted?.width ?? pre?.gridWidth ?? (measuring ? referenceWidth : displayWidth);
  const viewportHeight = accepted?.height ?? (measuring ? referenceHeight : displayHeight);
  const ids = [...viewChildren, ...viewOutside].filter((id) => id !== NOT_PLACED_YET);
  const markOf = (pair: Pair) =>
    drawingHooks.lineMark(
      pair.key,
      bundlesOf(pair).flatMap((bundle) => bundle.lines.map((line) => line.id))
    );
  const frameBadges = room ? [...drawingHooks.boxBadges(room, true)] : [];
  if (normalRoomRows() && !viewGroups.has("@quiet") && viewQuietOutside.size) {
    const count = [...viewQuietOutside].reduce((n, id) => n + (quietLines.get(id)?.count ?? 0), 0);
    frameBadges.push(
      countText(viewQuietOutside.size, "more neighbour", "more neighbours") +
        ", " +
        countText(count, "quiet line") +
        ": open the panel"
    );
  }
  const frameMark = room ? viewMark(room) : undefined;
  const frameTitle = room ? nm(room) : "";
  const frameFont = room ? cardFont(room) : FONT_B;
  const frameWidth = Math.min(
    280,
    Math.max(
      165,
      textW(frameTitle, frameFont) + 22,
      ...frameBadges.map((words) => textW(words, FONT_S) + 22)
    )
  );
  const headingHeight =
    16 +
    17 * viewWords(frameTitle, Math.min(frameWidth - 22, 128), frameFont).length +
    15 *
      frameBadges.reduce(
        (n, words) => n + viewWords(words, Math.min(frameWidth - 22, 128), FONT_S).length,
        0
      );
  const row = M.lines.find((line) => line.id === st.focusLine);
  if (row) {
    const key = pairKey(rep(row.from), rep(row.to));
    if (shownPairs.some((pair) => pair.key === key)) st.focus = key;
  }
  const focusNames = new Map<string, string>();
  for (const end of row ? [row.from, row.to] : []) {
    const box = rep(end);
    if (end !== box) focusNames.set(box, nm(end));
  }
  const marks = new Map(pairs.map((pair) => [pair.key, markOf(pair)]));
  const cardContents = ids.map((id) => {
    const title = visibleTitle(id),
      font = cardFont(id);
    const edge = room ? undefined : D.viewEdges?.[id];
    const side: Side =
      edge === "bottom" || edge === "left" || edge === "right"
        ? edge
        : (viewSide.get(id) ?? "inside");
    const notes = visibleCardBadges(id).map((badge) => badge.words);
    const description = cardDescription(id),
      endpoint = focusNames.get(id);
    const body = [...(endpoint ? [endpoint] : []), ...(description ? [description] : []), ...notes];
    const width = Math.max(
      152,
      twoLines(title, font) + 29,
      ...body.map((words) => twoLines(words, FONT_S) + 20)
    );
    return { id, side, title, font, body, width };
  });
  const measureCards = (limit: number, quietOnly = false) =>
    cardContents
      .filter(({ id }) =>
        grid
          ? !quietOnly && (authoredIds.has(id) || (fillGridEdges && !viewQuietOutside.has(id)))
          : viewQuietOutside.has(id) === quietOnly
      )
      .map(({ id, side, title, font, body, width }) => {
        const w = Math.min(limit, width);
        const h =
          15 +
          viewWords(title, w - 29, font).length * 17 +
          body.reduce((n, words) => n + viewWords(words, w - 20, FONT_S).length * 15, 0);
        return { id, side, w, h };
      });
  const labels = new Map(pairs.map((pair) => [pair.key, visibleEdgeLabel(pair)]));
  const layoutEdges = pairs.map((pair) => {
    const { w, h } = labelText(labels.get(pair.key)!);
    return { key: pair.key, from: pair.a, to: pair.b, labelWidth: w, labelHeight: h };
  });
  let layouts = viewLayouts.get(model);
  if (!layouts) {
    layouts = new Map();
    viewLayouts.set(model, layouts);
  }
  const layoutFor = (cards: ReturnType<typeof measureCards>) => {
    const layoutKey = JSON.stringify([
      room,
      width,
      viewportHeight,
      frameBadges,
      cards,
      layoutEdges,
    ]);
    let pending = layouts.get(layoutKey);
    if (!pending) {
      pending = layoutView({
        room,
        cards,
        edges: layoutEdges,
        width,
        height: viewportHeight,
        headingHeight,
        headingWidth: frameWidth,
        grid,
        fillGridEdges,
      }).catch((error: unknown) => {
        if (layouts.get(layoutKey) === pending) layouts.delete(layoutKey);
        throw error;
      });
      layouts.set(layoutKey, pending);
      if (layouts.size > 24) layouts.delete(layouts.keys().next().value!);
    }
    return pending;
  };
  let limit = Math.max(80, width - 32);
  let cards = measureCards(limit);
  let picture: Awaited<ReturnType<typeof layoutView>>;
  if (accepted) {
    const present = new Set(ids);
    picture = {
      cards: new Map(Object.entries(accepted.cards).filter(([id]) => present.has(id))),
      frame: accepted.frame,
      height: accepted.height,
      routes: new Map(),
    };
  } else if (pre) {
    picture = {
      cards: new Map(Object.entries(pre.cards)),
      frame: pre.frame,
      height: pre.height,
      routes: new Map(
        Object.entries(pre.routes).map(([k, pts]) => [k, pts.map(([x, y]) => ({ x, y }))])
      ),
      requiredWidth: pre.requiredWidth ? pre.width : undefined,
    };
  } else {
    picture = await layoutFor(cards);
    if (
      grid &&
      fillGridEdges &&
      picture.requiredWidth &&
      cards.some((card) => !authoredIds.has(card.id))
    )
      return doRender(request, false);
    const narrowerSteps = grid
      ? [Math.floor(width / 3), 240, 210, 180, 152, 112]
      : [Math.floor(width / 3), 152, 112];
    for (const narrower of narrowerSteps) {
      if (request !== renderRequest || !picture.requiredWidth) break;
      if (narrower >= limit || cards.every((card) => card.w <= narrower)) continue;
      limit = narrower;
      cards = measureCards(limit);
      picture = await layoutFor(cards);
    }
    if (grid && picture.requiredWidth && request === renderRequest) {
      width = picture.requiredWidth + 4;
      picture = await layoutFor(cards);
    }
    if (request !== renderRequest) return;
  }
  const gridExtras =
    !accepted && !!grid && [...picture.cards.keys()].some((id) => !authoredIds.has(id));
  const hasGridEndpoint = (id: string) => (id === room ? !!picture.frame : picture.cards.has(id));
  if (fixedGrid) pairs = pairs.filter((pair) => hasGridEndpoint(pair.a) && hasGridEndpoint(pair.b));
  const normalPairCount = pairs.length;
  const savedOmissions =
    pre?.acceptedRoomQuiet ??
    (accepted && st.quiet
      ? (D.precomputedLayouts?.[preKey] ?? runtimePrecomputed.get(preKey))?.acceptedRoomQuiet
      : undefined);
  const savedQuietKeys = new Set(savedOmissions?.map(({ key }) => key));
  const acceptedRows = new Set(Object.values(accepted?.lines ?? {}).flatMap(({ rows }) => rows));
  const currentNewLines = accepted
    ? layoutPairs
        .flatMap((pair) => {
          const rows = pairRowIds(pair);
          return Object.hasOwn(accepted.lines, pair.key) ||
            [...rows].some((id) => acceptedRows.has(id))
            ? []
            : [{ key: pair.key, count: rows.size }];
        })
        .sort((a, b) => a.count - b.count || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0))
    : [];
  const currentKeys = new Set(pairs.map(({ key }) => key));
  const acceptedQuiet = currentNewLines.filter(
    ({ key }) => savedQuietKeys.has(key) || !currentKeys.has(key)
  );
  const newDrawnLines = currentNewLines.filter(
    ({ key }) => !savedQuietKeys.has(key) && currentKeys.has(key)
  );
  if (accepted) {
    pairs = pairs.filter(({ key }) => !savedQuietKeys.has(key));
  } else {
    if (grid && !pre && gridExtras && pairs.length > selectionLimit)
      return doRender(request, false);
    if (grid) pairs = pairs.slice(0, selectionLimit);
  }
  const quietCards = accepted ? [] : measureCards(limit, true);
  const ordinaryLayout = picture;
  const height = picture.height;
  picture = positionQuietBoxes(picture, quietCards, width);
  const reserveQuietLanes = quietCards.length * 8 > quietFrameGap;
  selectionForm = false;
  selectionGroups = [];
  note.hidden = true;
  svg.dataset.viewForm = "normal";
  const routingWidth = reserveQuietLanes ? referenceWidth : width;
  const drawingWidth = D.referenceArea
    ? Math.max(routingWidth, 1220)
    : Math.max(routingWidth, canvasWidth);
  const { pin, scrollTop } = prepareDrawing(
    model,
    room,
    svg,
    canvas,
    drawingWidth,
    Math.max(picture.height, canvasHeight)
  );
  lastPairs = shownPairs;
  omittedPairs = [];
  let heading: Rect | null = null;
  if (room && picture.frame) {
    const { x, y, w, h } = picture.frame;
    const frame = el(
      "g",
      { class: "view-frame-group", ...(frameMark ? { "data-mark": frameMark.change } : {}) },
      svg
    );
    el("rect", { class: "view-frame", "data-id": room, x, y, width: w, height: h, rx: 10 }, frame);
    el("title", {}, frame, [frameTitle, frameMark?.words].filter(Boolean).join(". "));
    const name = el(
      "text",
      {
        class: `view-frame-name${frameFont === FONT_B_AGENT ? " agent" : ""}`,
        x: x + 10,
        y: y + 18,
      },
      frame
    );
    const wrapped = viewWords(frameTitle, w - 22, frameFont);
    wrapped.forEach((line, index) => {
      el("tspan", { x: x + 10, dy: index ? 17 : 0 }, name, `${index ? " " : ""}${line}`);
    });
    let baseline = y + 18 + wrapped.length * 17;
    for (const badge of frameBadges) {
      const lines = viewWords(badge, w - 22, FONT_S);
      drawBoxBadge(frame, room, { words: badge }, x + 10, baseline, lines);
      baseline += 15 * lines.length;
    }
    const right = Math.max(
      0,
      ...[...frame.querySelectorAll<SVGTextElement>("text")].map((text) => {
        const bounds = text.getBBox();
        return bounds.x + bounds.width - x + 4;
      })
    );
    heading = { x, y, w: right, h: baseline - y - 3 };
    if (reserveQuietLanes || picture.height > canvasHeight) {
      const header = heading.h + 8;
      const pinned = el(
        "svg",
        { width, height: header, viewBox: `0 ${y} ${width} ${header}` },
        pin
      );
      el("rect", { class: "pinned-frame-background", x, y, width: w, height: header }, pinned);
      for (const text of frame.querySelectorAll(":scope > text"))
        pinned.append(text.cloneNode(true));
      pin.dataset.frameTop = String(y);
    }
  }
  const edges = el("g", { class: "edges" }, svg);
  const boxes = el("g", { class: "nodes" }, svg);
  const faults: string[] = [];
  const fixedRects: Rect[] = [...picture.cards.values()];
  if (heading) fixedRects.push(heading);
  if (picture.frame) {
    const { x, y, w, h } = picture.frame;
    fixedRects.push(
      { x, y, w: 0, h },
      { x: x + w, y, w: 0, h },
      { x, y, w, h: 0 },
      { x, y: y + h, w, h: 0 }
    );
  }
  const viewArea = { x: 0, y: 0, w: width, h: height };
  const interiorOf = (pair: Pair) =>
    picture.frame &&
    ((pair.a === room && viewChildren.includes(pair.b)) ||
      (pair.b === room && viewChildren.includes(pair.a)))
      ? picture.frame
      : undefined;
  const endRect = (id: string) => (id === room ? picture.frame : picture.cards.get(id));
  const ends = new Map(
    pairs.flatMap((pair) => {
      const a = endRect(pair.a),
        b = endRect(pair.b);
      return a && b ? [[pair.key, [a, b] as [Rect, Rect]] as const] : [];
    })
  );
  const elkRoutes = new Map(picture.routes);
  const fullLabels = new Map(pairs.map((pair) => [pair.key, labelText(labels.get(pair.key)!)]));
  const labelOptions = new Map(
    pairs.map((pair) => {
      const full = labels.get(pair.key)!;
      const short = visibleEdgeLabel(pair, true);
      const first = visibleEdgeLabel(pair, true, 1);
      const candidates = [
        fullLabels.get(pair.key)!,
        labelText(full, 172),
        labelText(full, 128),
        labelText(short),
        labelText(short, 104),
        labelText(first, 104),
      ];
      if (normalRoomRows()) candidates.push(labelText(first, 76), labelText(first, 56));
      return [
        pair.key,
        [
          ...new Map(
            candidates.map((label) => [
              `${label.w}:${label.h}:${label.rows.map((row) => row.words).join(";")}`,
              label,
            ])
          ).values(),
        ],
      ];
    })
  );
  type Placement = { rect: Rect; label: ReturnType<typeof labelText> };
  const planLabels = (
    input: Map<string, Point[]>,
    first: string[] = [],
    preset = new Map<string, { rect: Rect; option: number }>(),
    nearFirst = true,
    on = false
  ) => {
    const routes = new Map(input);
    const labelRects = [...fixedRects];
    const presetRects = [...preset.values()].map(({ rect }) => rect);
    const firstLabel = labelRects.length;
    const routeRects = new Map(
      [...routes].map(([key, points]) => [
        key,
        points.slice(1).map((p, i) => pathBounds(points[i], p)),
      ])
    );
    const available = new Map(
      pairs.map((pair) => {
        const label = labelText(visibleEdgeLabel(pair, true, 1), 104);
        const own = routeRects.get(pair.key) ?? [];
        const foreign = [
          ...labelRects,
          ...presetRects,
          ...[...routeRects].flatMap(([key, segments]) => (key === pair.key ? [] : segments)),
        ];
        let slots = 0;
        for (const _ of labelSlots(own, label.w, label.h, width, height, foreign, true)) {
          if (++slots === 24) break;
        }
        return [pair.key, slots];
      })
    );
    const rank = (pair: Pair) => {
      const at = first.indexOf(pair.key);
      return at < 0 ? first.length : at;
    };
    const order = [...pairs].sort(
      (a, b) =>
        rank(a) - rank(b) ||
        available.get(a.key)! - available.get(b.key)! ||
        fullLabels.get(b.key)!.h - fullLabels.get(a.key)!.h ||
        fullLabels.get(b.key)!.w - fullLabels.get(a.key)!.w
    );
    const placed = new Map<string, Placement>();
    const problems: string[] = [],
      unclear: string[] = [];
    for (const pair of order) {
      const route = routes.get(pair.key);
      if (!route?.length) {
        problems.push(`no route between ${pair.a} and ${pair.b}`);
        continue;
      }
      const options = labelOptions.get(pair.key)!;
      const otherRoutes = [...routeRects].flatMap(([key, segments]) =>
        key === pair.key ? [] : segments
      );
      const own = routeRects.get(pair.key)!;
      const reservedElsewhere = [...preset].flatMap(([key, { rect }]) =>
        key === pair.key || placed.has(key) ? [] : [rect]
      );
      const foreign = [...labelRects, ...reservedElsewhere, ...otherRoutes];
      const ready = preset.get(pair.key);
      if (ready) {
        let longer: Placement | null = null;
        for (const label of on && !passesUnder(ready.rect, route)
          ? options
          : options.slice(0, ready.option)) {
          const rect = on
            ? onRoute(own, label.w, label.h, width, height, foreign, otherRoutes)
            : null;
          if (rect) {
            longer = { rect, label };
            break;
          }
          if (on) continue;
          const slot = besideRoute(own, label.w, label.h, width, height, foreign, otherRoutes);
          if (slot?.clear) {
            longer = { rect: slot.rect, label };
            break;
          }
        }
        const use = longer ?? { rect: ready.rect, label: options[ready.option] };
        labelRects.push(use.rect);
        placed.set(pair.key, use);
        continue;
      }
      const area = interiorOf(pair) ?? viewArea;
      const hull = ends.get(pair.key);
      const near = hull
        ? (() => {
            const x0 = Math.max(area.x, Math.min(hull[0].x, hull[1].x) - 40),
              y0 = Math.max(area.y, Math.min(hull[0].y, hull[1].y) - 40);
            const x1 = Math.min(
              area.x + area.w,
              Math.max(hull[0].x + hull[0].w, hull[1].x + hull[1].w) + 40
            );
            const y1 = Math.min(
              area.y + area.h,
              Math.max(hull[0].y + hull[0].h, hull[1].y + hull[1].h) + 40
            );
            return { x: x0, y: y0, w: Math.max(0, x1 - x0), h: Math.max(0, y1 - y0) };
          })()
        : area;
      let found: Placement | null = null;
      let close: Placement | null = null;
      if (on)
        for (const label of options) {
          const rect = onRoute(own, label.w, label.h, width, height, foreign, otherRoutes);
          if (rect) {
            found = { rect, label };
            break;
          }
        }
      if (!found)
        for (const label of options) {
          const slot = besideRoute(own, label.w, label.h, width, height, foreign, otherRoutes);
          if (!slot) continue;
          if (slot.clear) {
            found = { rect: slot.rect, label };
            break;
          }
          close ??= { rect: slot.rect, label };
        }
      if (!found && close) {
        found = close;
        unclear.push(pair.key);
      }
      if (!found && !normalRoomRows()) {
        let best: {
          detour: NonNullable<ReturnType<typeof routePastLabel>>;
          label: ReturnType<typeof labelText>;
        } | null = null;
        for (const bounds of nearFirst ? [near, area] : [area]) {
          for (const clear of bounds === area ? [true, false] : [true]) {
            const padding = labelClearance - 3;
            const obstacles = [
              ...(clear
                ? labelRects.map((rect, index) =>
                    index < firstLabel
                      ? rect
                      : {
                          x: rect.x - padding,
                          y: rect.y - padding,
                          w: rect.w + 2 * padding,
                          h: rect.h + 2 * padding,
                        }
                  )
                : labelRects),
              ...reservedElsewhere,
            ];
            for (const label of options) {
              const detour = routePastLabel(route, label, bounds, obstacles, otherRoutes, clear);
              if (
                detour &&
                (bounds === area || !detour.crossings) &&
                (!best || detour.crossings < best.detour.crossings)
              )
                best = { detour, label };
              if (best?.detour.crossings === 0) break;
            }
            if (!best)
              for (const label of [...options].reverse()) {
                const routed = routeThroughLabel(
                  route,
                  label.w,
                  label.h,
                  bounds,
                  obstacles,
                  otherRoutes,
                  clear
                );
                const crossings = routed ? crossingsWith(routed.points, otherRoutes) : 0;
                if (routed && (bounds === area || !crossings)) {
                  best = { detour: { ...routed, crossings }, label };
                  break;
                }
              }
            if (best) break;
          }
          if (best || found || bounds === area) break;
        }
        if (best) {
          const { detour, label } = best;
          unclear.push(pair.key);
          routes.set(pair.key, detour.points);
          routeRects.set(
            pair.key,
            detour.points.slice(1).map((p, i) => pathBounds(detour.points[i], p))
          );
          found = { rect: detour.rect, label };
        }
      }
      if (found) {
        labelRects.push(found.rect);
        placed.set(pair.key, found);
      } else {
        problems.push(`no label for ${pair.a} and ${pair.b}`);
        unclear.push(pair.key);
      }
    }
    const rects = new Map([...placed].map(([key, { rect }]) => [key, rect]));
    const shortened = [...placed].reduce(
      (n, [key, { label }]) => n + labelOptions.get(key)!.indexOf(label),
      0
    );
    return {
      routes,
      routeRects,
      placed,
      rects,
      order,
      problems,
      unclear,
      shortened,
      score: legibility(routes, rects, ends, picture.cards),
    };
  };
  const preChosen = pre
    ? (() => {
        const routes = new Map<string, Point[]>(
          Object.entries(pre.routes).map(([k, pts]) => [k, pts.map(([x, y]) => ({ x, y }))])
        );
        const routeRects = new Map(
          [...routes].map(([k, pts]) => [k, pts.slice(1).map((p, i) => pathBounds(pts[i], p))])
        );
        const placed = new Map<string, Placement>();
        for (const [k, item] of Object.entries(pre.placed)) {
          const opts = labelOptions.get(k);
          if (opts?.length)
            placed.set(k, { rect: item.rect, label: opts[Math.min(item.optIdx, opts.length - 1)] });
        }
        const rects = new Map([...placed].map(([k, { rect }]) => [k, rect]));
        const byKey = new Map(pairs.map((p) => [p.key, p]));
        const order = pre.order.map((k) => byKey.get(k)).filter((p): p is Pair => !!p);
        return {
          routes,
          routeRects,
          placed,
          rects,
          order,
          problems: [] as string[],
          unclear: [] as string[],
          shortened: 0,
          score: { bends: 0, length: 0, crossings: 0, onCard: 0, badLabel: 0 } as any,
        };
      })()
    : null;
  const shapes = [...picture.cards.values()];
  const spacing = (drawing: { routeRects: Map<string, Rect[]>; rects: Map<string, Rect> }) =>
    hasSpacingFinding(shapes, picture.frame, drawing.routeRects, drawing.rects);
  const seedRoutes = new Map<string, Point[]>();
  const seedRuns = new Map<string, Rect[]>();
  const seedLabels = new Map<string, Placement>();
  const seedWithoutLabel = new Set<string>();
  const seedOrder = Object.keys(accepted?.lines ?? {});
  const portTolerance = 0.1;
  const onBorder = ({ x, y }: Point, { x: left, y: top, w, h }: Rect) => {
    const right = left + w,
      bottom = top + h;
    return (
      x >= left - portTolerance &&
      x <= right + portTolerance &&
      y >= top - portTolerance &&
      y <= bottom + portTolerance &&
      Math.min(Math.abs(x - left), Math.abs(x - right), Math.abs(y - top), Math.abs(y - bottom)) <=
        portTolerance
    );
  };
  if (accepted && !pre)
    for (const pair of pairs) {
      const seed = accepted.lines[pair.key];
      const [a, b] = ends.get(pair.key) ?? [];
      if (!seed || seed.points.length < 2 || !a || !b) continue;
      const route = seed.points.map(([x, y]) => ({ x, y }));
      const first = route[0],
        last = route.at(-1)!;
      if (!onBorder(first, a) || !onBorder(last, b)) {
        if (!onBorder(first, b) || !onBorder(last, a)) continue;
        route.reverse();
      }
      const runs = route.slice(1).map((point, i) => pathBounds(route[i], point));
      if (
        route.some(
          ({ x, y }) =>
            !Number.isFinite(x) || !Number.isFinite(y) || x < 0 || x > width || y < 0 || y > height
        ) ||
        !runs.some((run) => run.w || run.h) ||
        runs.some(
          (run) =>
            (run.w && run.h) ||
            (heading && touches(heading, run)) ||
            shapes.some((shape) => touches(shape, run, -portTolerance))
        )
      )
        continue;
      seedRoutes.set(pair.key, route);
      seedRuns.set(pair.key, runs);
      const rect = seed.label;
      if (
        rect &&
        within(rect, viewArea, 0) &&
        runs.some((run) => touches(run, rect, 3)) &&
        !shapes.some((shape) => touches(shape, rect)) &&
        (!heading || !touches(heading, rect)) &&
        ![...seedLabels.values()].some(({ rect: other }) => touches(other, rect))
      ) {
        const options = labelOptions.get(pair.key)!;
        const label =
          options.find(({ w, h }) => Math.abs(w - rect.w) < 0.1 && Math.abs(h - rect.h) < 0.1) ??
          options.find(({ w, h }) => w <= rect.w && h <= rect.h);
        if (label) seedLabels.set(pair.key, { rect, label });
      } else if (!rect) {
        const ids = pairRowIds(pair);
        if (seed.rows.length === ids.size && seed.rows.every((id) => ids.has(id)))
          seedWithoutLabel.add(pair.key);
      }
    }
  const routePlan = () => {
    const byKey = new Map(pairs.map((pair) => [pair.key, pair]));
    if (
      accepted &&
      !pre &&
      pairs.every(
        ({ key }) => seedRoutes.has(key) && (seedLabels.has(key) || seedWithoutLabel.has(key))
      )
    ) {
      const routes = new Map([...seedRoutes].filter(([key]) => byKey.has(key)));
      const routeRects = new Map([...seedRuns].filter(([key]) => byKey.has(key)));
      const placed = new Map([...seedLabels].filter(([key]) => byKey.has(key)));
      const rects = new Map([...placed].map(([key, { rect }]) => [key, rect]));
      const order = seedOrder.flatMap((key) => {
        const pair = byKey.get(key);
        return pair ? [pair] : [];
      });
      const chosen = {
        routes,
        routeRects,
        placed,
        rects,
        order,
        problems: [],
        unclear: [],
        shortened: 0,
        score: legibility(routes, rects, ends, picture.cards),
      };
      if (!spacing(chosen))
        return {
          chosen,
          elkScore: chosen.score,
          best: null,
          planName: "accepted routes",
          plans: [],
        };
    }
    const initial = accepted ? new Map<string, Point[]>() : new Map(elkRoutes);
    if (!preChosen)
      for (const pair of pairs) {
        let route = seedRoutes.get(pair.key) ?? elkRoutes.get(pair.key);
        if (!route) {
          const [a, b] = ends.get(pair.key) ?? [];
          if (a && b)
            route =
              routeBetweenCards(a, b, width, height, fixedRects, interiorOf(pair)) ?? undefined;
          if (route) elkRoutes.set(pair.key, route);
        }
        if (route) initial.set(pair.key, route);
      }
    let chosen = preChosen ?? planLabels(initial, [], new Map(), false);
    const elkScore = chosen.score,
      elkSpacing = spacing(chosen);
    if (accepted && !pre && !elkSpacing && !chosen.problems.length && !chosen.score.behind) {
      return { chosen, elkScore, best: null, planName: "accepted route seeds", plans: [] };
    }
    const plans: {
      plan: string;
      score: typeof elkScore;
      spacing: boolean;
      unclear: number;
      problems: number;
    }[] = [];
    type Candidate = typeof chosen & { spacing: boolean; plan: string };
    const candidates: Candidate[] = [];
    const consider = (plan: string, candidate: typeof chosen) => {
      const drawing = { ...candidate, spacing: spacing(candidate), plan };
      plans.push({
        plan,
        score: drawing.score,
        spacing: drawing.spacing,
        unclear: drawing.unclear.length,
        problems: drawing.problems.length,
      });
      candidates.push(drawing);
    };
    for (const on of !preChosen && pairs.length ? [false, true] : []) {
      consider(
        on ? "layered, labels on lines" : "layered, labels near ends",
        planLabels(initial, [], new Map(), true, on)
      );
    }
    for (const keep of !preChosen && pairs.length
      ? (["none", "shortest", "longest", "room"] as const)
      : []) {
      const gridded = room === null && !picture.frame && !!fixedGrid;
      const legible = legibleRoutes({
        width,
        height,
        cards: picture.cards,
        frame: picture.frame,
        room,
        inside: new Set(gridded ? [] : viewChildren),
        blocked: heading ? [heading] : [],
        reserve: keep !== "room",
        edges: pairs.map((pair) => {
          const options = labelOptions.get(pair.key)!.map(({ w, h }) => ({ w, h }));
          return {
            key: pair.key,
            a: pair.a,
            b: pair.b,
            labels: keep === "none" ? [] : keep === "shortest" ? options.slice(-1) : options,
          };
        }),
      });
      if (!legible || !pairs.every((pair) => legible.routes.has(pair.key))) continue;
      const presets =
        keep === "shortest"
          ? new Map(
              [...legible.labels].map(([key, label]) => [
                key,
                { ...label, option: labelOptions.get(key)!.length - 1 },
              ])
            )
          : legible.labels;
      let first: string[] = [],
        last = planLabels(legible.routes, [], presets, true, true);
      for (let attempt = 0; attempt <= 3; attempt++) {
        consider(`legible, labels kept: ${keep}`, last);
        if (!last.unclear.length || attempt === 3) break;
        first = [...new Set([...last.unclear, ...first])];
        last = planLabels(legible.routes, first, presets, true, true);
      }
    }
    let best: Candidate | null = null;
    for (const candidate of candidates) {
      if (!best) {
        best = candidate;
        continue;
      }
      if (candidate.spacing !== best.spacing) {
        if (!candidate.spacing) best = candidate;
        continue;
      }
      if (
        accepted &&
        !candidate.spacing &&
        !!candidate.problems.length !== !!best.problems.length
      ) {
        if (!candidate.problems.length) best = candidate;
        continue;
      }
      if (
        moreLegible(candidate.score, best.score) ||
        (!moreLegible(best.score, candidate.score) &&
          (candidate.unclear.length < best.unclear.length ||
            (candidate.unclear.length === best.unclear.length &&
              (candidate.shortened < best.shortened ||
                (candidate.shortened === best.shortened &&
                  candidate.score.bends < best.score.bends)))))
      )
        best = candidate;
    }
    if (
      best &&
      best.problems.length <= chosen.problems.length &&
      (!best.spacing || elkSpacing) &&
      (moreLegible(best.score, chosen.score) ||
        ((fixedGrid || normalRoomRows()) && elkSpacing && !best.spacing) ||
        (accepted && !best.problems.length && !best.spacing && chosen.problems.length))
    )
      chosen = best;
    const planName = pre ? pre.plan : chosen === best ? (best?.plan ?? "layered") : "layered";
    return { chosen, elkScore, best, planName, plans };
  };
  let plan = routePlan();
  if (accepted && !pre) {
    while (spacing(plan.chosen) || plan.chosen.problems.length) {
      const line = newDrawnLines.shift();
      if (!line) {
        const acceptedRoomFallback = spacing(plan.chosen)
          ? "The accepted lines still have a spacing conflict on the accepted grid."
          : "The accepted lines could not all be routed and labelled on the accepted grid.";
        return renderSelection({
          normalLines: pairs.length,
          normalSpacing: true,
          acceptedRoomFallback,
        });
      }
      acceptedQuiet.push(line);
      pairs = pairs.filter((pair) => pair.key !== line.key);
      plan = routePlan();
    }
  }
  let { chosen } = plan;
  const { elkScore, best, planName, plans } = plan;
  if (grid && !accepted && !pre && (spacing(chosen) || chosen.problems.length)) {
    if (gridExtras) return doRender(request, false);
    const shapes = [...picture.cards.values()];
    const routeRects = new Map<string, Rect[]>();
    const rects = new Map<string, Rect>();
    const order = chosen.order.filter(({ key }) => {
      const runs = chosen.routeRects.get(key),
        label = chosen.rects.get(key);
      if (!runs?.length || !label) return false;
      routeRects.set(key, runs);
      rects.set(key, label);
      if (!hasSpacingFinding(shapes, picture.frame, routeRects, rects, key)) return true;
      routeRects.delete(key);
      rects.delete(key);
      return false;
    });
    chosen = {
      ...chosen,
      routeRects,
      rects,
      order,
      routes: new Map([...chosen.routes].filter(([key]) => rects.has(key))),
      placed: new Map([...chosen.placed].filter(([key]) => rects.has(key))),
      problems: [],
      unclear: chosen.unclear.filter((key) => rects.has(key)),
    };
  }
  faults.push(...chosen.problems);
  const drawing = reserveQuietLanes
    ? positionQuietBoxes(
        ordinaryLayout,
        quietCards,
        routingWidth,
        [...chosen.routeRects.values()].flat().concat([...chosen.rects.values()])
      )
    : picture;
  const drawingHeight = drawing.height;
  if (reserveQuietLanes) sizeDrawing(svg, drawingWidth, Math.max(drawingHeight, canvasHeight));
  const cardIds = accepted ? drawing.cards.keys() : [...cards, ...quietCards].map(({ id }) => id);
  for (const id of cardIds) {
    const rect = drawing.cards.get(id);
    if (!rect) {
      if (!grid || authoredIds.has(id)) faults.push(`no box for ${id}`);
      continue;
    }
    drawViewCard(boxes, id, rect, focusNames.get(id), undefined, !!accepted);
    if (
      rect.x < 0 ||
      rect.y < 0 ||
      rect.x + rect.w > routingWidth ||
      rect.y + rect.h > drawingHeight
    )
      faults.push(`box outside the view: ${id}`);
  }
  const tones = toneLines(
    chosen.order.map((pair) => pair.key),
    chosen.routes,
    chosen.rects
  );
  for (const pair of chosen.order) {
    const route = chosen.routes.get(pair.key);
    if (!route?.length) continue;
    const tone = tones.get(pair.key)!;
    const mark = marks.get(pair.key);
    const placed = chosen.placed.get(pair.key);
    const drawn = placed?.label.rows.map((row) => row.words).join(", ");
    const checkedLabel = lineCheckLabel(pair);
    const accessible = [
      drawn,
      checkedLabel,
      mark && markText[mark],
      ...bundlesOf(pair).map((bundle) => bundleSay(bundle)),
    ]
      .filter(Boolean)
      .join("; ");
    const g = el(
      "g",
      {
        class: `edge${st.focus === pair.key ? " focus" : ""}`,
        "data-id": pair.key,
        "data-kinds": lineKinds(pair),
        style: `--tone:${lineTones[tone]}`,
        tabindex: 0,
        role: "button",
        "aria-label": accessible,
        ...(mark ? { "data-mark": mark } : {}),
      },
      edges
    );
    el("title", {}, g, accessible);
    const d = route.map(({ x, y }, i) => `${i ? "L" : "M"}${x},${y}`).join(" ");
    el("path", { class: "l", d, ...lineHeads(pair, tone) }, g);
    el("path", { class: "flow", d }, g);
    el("path", { class: "hit", d }, g);
    const frameRect =
      room && D.frameEndNote && (pair.a === room || pair.b === room) ? picture.frame : null;
    if (frameRect && room) {
      const f: Rect = frameRect;
      const onBorder = ({ x, y }: Point) =>
        Math.min(
          Math.abs(x - f.x),
          Math.abs(x - f.x - f.w),
          Math.abs(y - f.y),
          Math.abs(y - f.y - f.h)
        ) < 3;
      const at = [route[0], route.at(-1)!].find(onBorder);
      if (at)
        el(
          "rect",
          {
            class: "frame-end",
            x: at.x - 5,
            y: at.y - 5,
            width: 10,
            height: 10,
            fill: lineTones[tone],
            "data-frame-end": room,
          },
          g
        );
    }
    if (placed) {
      const { rect, label } = placed;
      el("rect", { x: rect.x, y: rect.y, width: rect.w, height: rect.h, rx: 1, class: "lbg" }, g);
      let baseline = rect.y + 14;
      for (const row of label.rows) {
        const name = el(
          "text",
          {
            x: rect.x + 5,
            y: baseline,
            ...(row.kind ? { "data-kind": row.kind } : {}),
            ...(row.parts ? { "data-parts": row.parts } : {}),
            ...(row.more ? { "data-more": row.more } : {}),
            ...(row.agent ? { "data-agent": "", style: "font-style:italic;fill:#6f42c1" } : {}),
          },
          g
        );
        for (const [i, line] of row.lines.entries())
          el(
            "tspan",
            { x: rect.x + 5, dy: i ? label.lineHeight : 0 },
            name,
            `${i ? " " : ""}${line}`
          );
        baseline += label.lineHeight * row.lines.length;
      }
    }
    if (checkedLabel) {
      const at = placed ? labelMarkPoint(placed.rect) : route[Math.floor(route.length / 2)];
      drawLineCheckMark(g, pair, at, checkedLabel);
    }
    g.addEventListener("click", (event) => {
      event.stopPropagation();
      st.focus = st.focus === pair.key ? null : pair.key;
      st.sel = null;
      st.focusLine = null;
      commit();
      railHandle?.highlightBox(null);
      void render().then(showPanel);
    });
    wireLineTrace(g, svg);
  }
  const drawnHeight = Number(svg.getAttribute("height")),
    shown = canvas.clientHeight;
  if (noticeShift() > 0 && drawnHeight > shown) {
    const bounds = svg.getBBox();
    if (bounds.y + bounds.height <= shown) {
      svg.setAttribute("height", String(shown));
      svg.setAttribute("viewBox", `0 0 ${svg.getAttribute("width")} ${shown}`);
    }
  }
  canvas.scrollTop = scrollTop;
  syncPinnedFrame();
  const normalSpacing = !pre && (measuring || !!fixedGrid) && spacing(chosen);
  if (measuring) {
    const decision = { normalLines: pairs.length, normalSpacing };
    decisions.set(decisionKey, decision);
    if (normalSpacing) return renderSelection(decision);
    if (displayWidth !== width || displayHeight !== viewportHeight) return doRender(request);
  }
  if (st.quiet) {
    const quietPairs = shownPairs.filter(
      (pair) =>
        pair.a !== NOT_PLACED_YET &&
        pair.b !== NOT_PLACED_YET &&
        (!fixedGrid || (hasGridEndpoint(pair.a) && hasGridEndpoint(pair.b)))
    );
    drawQuietRoutes(
      edges,
      layoutPairs,
      quietPairs,
      drawing.cards,
      picture.frame,
      room,
      routingWidth,
      drawingHeight,
      fixedGrid ? [] : faults
    );
  }
  const drawnKeys = new Set(
    [...edges.querySelectorAll<SVGGElement>("g.edge[data-id]")].map((edge) => edge.dataset.id)
  );
  const present = new Set([...viewChildren, ...viewOutside, ...viewQuietOutside]);
  const textBoxes = fixedGrid
    ? [...present].filter((id) => !picture.cards.has(id))
    : present.has(NOT_PLACED_YET)
      ? [NOT_PLACED_YET]
      : [];
  const quietKeys = new Set(acceptedQuiet.map(({ key }) => key));
  const acceptedRoomQuiet = currentNewLines.filter(({ key }) => quietKeys.has(key));
  omittedPairs = [
    ...layoutPairs.filter(({ key }) => quietKeys.has(key)),
    ...shownPairs.filter(({ key }) => !drawnKeys.has(key) && !quietKeys.has(key)),
  ];
  lastPairs = fixedGrid
    ? shownPairs.filter((pair) => drawnKeys.has(pair.key))
    : shownPairs.filter((pair) => pair.a !== NOT_PLACED_YET && pair.b !== NOT_PLACED_YET);
  note.replaceChildren();
  appendDiagramOverflow(note, textBoxes, omittedPairs, !!fixedGrid, acceptedRoomQuiet);
  note.hidden = !note.hasChildNodes();
  const authoredGrid: AuthoredGridReport | undefined = grid && {
    unnamed: [...present]
      .filter((id) => !authoredIds.has(id))
      .map((id) => ({
        id,
        name: nm(id),
        kind: viewChildren.includes(id) ? "piece" : "neighbour",
        placed: picture.cards.has(id),
      })),
    missing: grid.flatMap((row, r) =>
      row.flatMap((id, c) => (id && !present.has(id) ? [{ id, row: r + 1, column: c + 1 }] : []))
    ),
  };
  retrace(svg);
  showViewPath();
  refreshSearch();
  updateBar();
  const checkObj = {
    faults,
    boxes: picture.cards.size,
    lines: lastPairs.length,
    over: [],
    moved: null,
    at: performance.now(),
    requiredWidth: picture.requiredWidth,
    width: canvasWidth,
    height: drawingHeight,
    normalLines: remembered?.normalLines ?? normalPairCount,
    normalSpacing,
    ...(authoredGrid ? { authoredGrid, undrawnPairs: omittedPairs.length } : {}),
    ...(accepted ? { acceptedRoomQuiet } : {}),
    labelDetours: normalRoomRows()
      ? labelDetours(
          heading ? [...picture.cards.values(), heading] : [...picture.cards.values()],
          chosen.routes,
          chosen.rects
        )
      : [],
    routes: {
      chosen: pre ? "legible" : chosen.score === elkScore ? "layered" : "legible",
      plan: planName,
      plans,
      layered: elkScore,
      legible: best?.score ?? null,
      legibleSpacing: best?.spacing ?? null,
    },
  };
  (window as any).__check = checkObj;
  if (canCacheDom) {
    if (!pre) {
      const placedOut: Record<string, { rect: Rect; optIdx: number }> = {};
      for (const [k, pl] of chosen.placed) {
        const idx = labelOptions.get(k)?.indexOf(pl.label) ?? 0;
        placedOut[k] = { rect: pl.rect, optIdx: Math.max(0, idx) };
      }
      runtimePrecomputed.set(preKey, {
        width: drawingWidth,
        height: drawingHeight,
        requiredWidth: !!picture.requiredWidth,
        frame: picture.frame,
        cards: Object.fromEntries([...picture.cards.entries()]),
        routes: Object.fromEntries(
          [...chosen.routes.entries()].map(([k, pts]) => [
            k,
            pts.map(
              (p) => [Math.round(p.x * 10) / 10, Math.round(p.y * 10) / 10] as [number, number]
            ),
          ])
        ),
        placed: placedOut,
        order: chosen.order.map((p) => p.key),
        plan: planName,
        ...(authoredGrid ? { authoredGrid, gridWidth: width } : {}),
        ...(accepted ? { acceptedRoomQuiet } : {}),
      });
    }
    flatSvgCache.set(domKey, {
      svg,
      lastPairs,
      omittedPairs,
      unchecked: uncheckedByLine,
      overflow: [...note.childNodes],
      check: checkObj,
    });
    savedFlatSvgs.add(svg);
  }
}

function appendDiagramOverflow(
  note: HTMLElement,
  ids: string[],
  pairs: Pair[],
  showOtherPairs: boolean,
  acceptedQuiet: AcceptedRoomQuiet[] = []
) {
  const boxes = new Set(ids);
  const shownLines = (pairs: Pair[]) =>
    new Set(pairs.flatMap((pair) => [...pairRowIds(pair)])).size;
  const link = (
    words: string,
    room: string,
    sel: string | null,
    focus: string | null,
    open: () => void
  ) => {
    const href = new URLSearchParams(stateHash().slice(1));
    for (const key of ["v", "s", "f", "l", "flat"]) href.delete(key);
    if (room !== entryRoom()) href.set("v", room);
    else if (!sel && !focus) href.set("flat", "1");
    if (sel) href.set("s", sel);
    if (focus) href.set("f", focus);
    const a = document.createElement("a");
    const url = new URL(frame.viewURL());
    url.hash = href.toString();
    a.href = url.href;
    a.target = "_top";
    a.textContent = words;
    a.onclick = (event) => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      event.preventDefault();
      open();
    };
    return a;
  };
  const appendBoxes = (label: string, ids: string[]) => {
    if (!ids.length) return;
    const row = document.createElement("span");
    row.style.display = "block";
    if (label) row.append(`${label}: `);
    for (const [index, id] of ids.entries()) {
      if (index) row.append(", ");
      const room = M.nodes[id]?.children.length || boxViews().group(id) ? id : st.room;
      const a = link(nm(id), room, id, null, () => {
        if (viewGroups.has(id)) void goToRoom(st.room, id);
        else void goToRoom(room, id, room !== id, viewLocation());
      });
      a.dataset.overflowBox = id;
      if (cardFont(id) === FONT_B_AGENT) a.style.cssText = "font-style:italic;color:#6f42c1";
      const quiet = st.quiet ? 0 : (quietLines.get(id)?.count ?? 0);
      const count = shownLines(pairs.filter((pair) => pair.a === id || pair.b === id)) + quiet;
      const pieces =
        id === NOT_PLACED_YET ? `${countText(M.nodes[id]?.children.length ?? 0, "piece")}, ` : "";
      row.append(a, ` (${pieces}${countText(count, "connection")})`);
    }
    note.append(row);
  };
  appendBoxes(
    "",
    ids.filter((id) => id === NOT_PLACED_YET)
  );
  const pieces = ids.filter((id) => id !== NOT_PLACED_YET && viewChildren.includes(id));
  const neighbours = ids.filter((id) => id !== NOT_PLACED_YET && !viewChildren.includes(id));
  appendBoxes(countText(pieces.length, "more piece"), pieces);
  appendBoxes(countText(neighbours.length, "more neighbour"), neighbours);
  const quietKeys = new Set(acceptedQuiet.map(({ key }) => key));
  const omittedByKey = new Map(pairs.map((pair) => [pair.key, pair]));
  const quietPairs = acceptedQuiet.flatMap(({ key }) => {
    const pair = omittedByKey.get(key);
    return pair ? [pair] : [];
  });
  const appendPairs = (listed: Pair[], noun: string) => {
    if (!listed.length) return;
    const row = document.createElement("span");
    row.style.display = "block";
    row.append(`${countText(shownLines(listed), noun)} listed here: `);
    for (const [index, pair] of listed.entries()) {
      if (index) row.append(", ");
      const a = link(
        `${nm(pair.a)} ↔ ${nm(pair.b)} (${pairRowIds(pair).size})`,
        st.room,
        null,
        pair.key,
        () => {
          st.sel = null;
          focusSelectionGroup(pair.key);
        }
      );
      a.dataset.overflowPair = pair.key;
      a.title = pairAccessibleLabel(pair, null);
      row.append(a);
    }
    note.append(row);
  };
  appendPairs(quietPairs, "quiet connection");
  if (showOtherPairs)
    appendPairs(
      pairs.filter((pair) => !boxes.has(pair.a) && !boxes.has(pair.b) && !quietKeys.has(pair.key)),
      "connection"
    );
  note.style.maxHeight = "7rem";
  note.style.overflowY = "auto";
}

const traced: { hover: Element | null; focus: Element | null } = { hover: null, focus: null };
function wireLineTrace(line: SVGElement, svg: SVGSVGElement) {
  line.addEventListener("pointerenter", () => {
    if (isHoverGated()) return;
    traced.hover = line;
    retrace(svg);
  });
  line.addEventListener("pointerleave", () => {
    if (traced.hover === line) traced.hover = null;
    retrace(svg);
  });
  line.addEventListener("focus", () => {
    traced.focus = line;
    retrace(svg);
  });
  line.addEventListener("blur", () => {
    if (traced.focus === line) traced.focus = null;
    retrace(svg);
  });
}
function wireBoxTrace(box: SVGElement, svg: SVGSVGElement) {
  const bid = (box as SVGGElement).dataset.id ?? null;
  box.addEventListener("pointerenter", () => {
    if (isHoverGated()) return;
    traced.hover = box;
    retrace(svg);
    railHandle?.highlightBox(bid);
  });
  box.addEventListener("pointerleave", () => {
    if (traced.hover === box) traced.hover = null;
    retrace(svg);
    railHandle?.highlightBox(st.sel);
  });
  box.addEventListener("focus", () => {
    traced.focus = box;
    retrace(svg);
    railHandle?.highlightBox(bid);
  });
  box.addEventListener("blur", () => {
    if (traced.focus === box) traced.focus = null;
    retrace(svg);
    railHandle?.highlightBox(st.sel);
  });
}
function retrace(svg: Element) {
  for (const element of svg.querySelectorAll(".traced")) element.classList.remove("traced");
  const selectedEl = st.focus
    ? svg.querySelector(`g.edge[data-id="${CSS.escape(st.focus)}"]`)
    : st.sel && st.sel !== st.room
      ? svg.querySelector(`g.node[data-id="${CSS.escape(st.sel)}"]`)
      : null;
  const line = traced.hover ?? traced.focus ?? selectedEl;
  const box = line?.matches("g.node") ? line : null;
  svg.classList.toggle(
    "tracing",
    !!line && (!box || (svg as SVGSVGElement).dataset.viewForm === "normal")
  );
  if (!line) return;
  line.classList.add("traced");
  if (box) {
    const id = (box as SVGGElement).dataset.id!;
    for (const edge of svg.querySelectorAll<SVGGElement>("g.edge[data-id]")) {
      const ends = edge.dataset.id!.split("⇄");
      if (!ends.includes(id)) continue;
      edge.classList.add("traced");
      for (const end of ends)
        svg
          .querySelector(
            `g.node[data-id="${CSS.escape(end)}"], rect.view-frame[data-id="${CSS.escape(end)}"]`
          )
          ?.classList.add("traced");
    }
    return;
  }
  for (const id of (line as SVGGElement).dataset.id!.split("⇄")) {
    const end = CSS.escape(id);
    svg
      .querySelector(`g.node[data-id="${end}"], rect.view-frame[data-id="${end}"]`)
      ?.classList.add("traced");
  }
}
function sizeDrawing(svg: SVGSVGElement, width: number, height: number) {
  svg.style.setProperty("--diagram-width", `${width}px`);
  svg.setAttribute("width", String(width));
  svg.setAttribute("height", String(height));
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
}
function newFlatSvg() {
  const current = $("svg") as unknown as SVGSVGElement;
  if (!savedFlatSvgs.has(current)) return current;
  const next = current.cloneNode(false) as SVGSVGElement;
  current.replaceWith(next);
  return next;
}
function prepareDrawing(
  model: ViewModel,
  room: string | null,
  svg: SVGSVGElement,
  canvas: HTMLElement,
  width: number,
  height: number
) {
  traced.hover = traced.focus = null;
  svg.classList.remove("tracing");
  if (drawnView) {
    let positions = viewScroll.get(drawnView.model);
    if (!positions) {
      positions = new Map();
      viewScroll.set(drawnView.model, positions);
    }
    positions.set(drawnView.room, canvas.scrollTop);
  }
  drawnView = { model, room };
  const scrollTop = viewScroll.get(model)?.get(room) ?? 0;
  const pin = $("pinned-frame");
  pin.hidden = true;
  delete pin.dataset.frameTop;
  pin.replaceChildren();
  sizeDrawing(svg, width, height);
  svg.replaceChildren();
  const defs = el("defs", {}, svg);
  const marker = el(
    "marker",
    {
      id: "arrow",
      viewBox: "0 0 10 10",
      refX: 9,
      refY: 5,
      markerWidth: 6,
      markerHeight: 6,
      orient: "auto-start-reverse",
    },
    defs
  );
  el("path", { d: "M0,0 L10,5 L0,10 z", fill: "#57606a" }, marker);
  for (const [tone, color] of lineTones.entries()) {
    const toned = el(
      "marker",
      {
        id: `arrow-${tone}`,
        viewBox: "0 0 10 10",
        refX: 9,
        refY: 5,
        markerWidth: 6,
        markerHeight: 6,
        orient: "auto-start-reverse",
      },
      defs
    );
    el("path", { d: "M0,0 L10,5 L0,10 z", fill: color }, toned);
  }
  return { pin, scrollTop };
}

function groupedSelectionPairs(
  pairs: Pair[],
  source: string,
  sections: Map<string, string>,
  room: string | null,
  group = pairs.length > selectionLimit
) {
  if (!group) return pairs;
  const grouped = new Map<string, Pair>();
  for (const pair of pairs) {
    const other = pair.a === source ? pair.b : pair.a;
    const target = sections.get(other) ?? room ?? other;
    if (target === source) continue;
    const [a, b] = [source, target].sort();
    const key = pairKey(a, b);
    let edge = grouped.get(key);
    if (!edge) {
      edge = { key, a, b, ab: null, ba: null, un: null };
      grouped.set(key, edge);
    }
    for (const bundle of bundlesOf(pair)) {
      const from = bundle.undirected ? a : bundle.from === source ? source : target;
      const to = from === source ? target : source;
      const direction = bundle.undirected ? "un" : from === a ? "ab" : "ba";
      const merged = edge[direction] ?? {
        from,
        to,
        lines: [],
        label: "",
        agent: false,
        undirected: bundle.undirected,
      };
      merged.lines.push(...bundle.lines);
      edge[direction] = merged;
    }
  }
  for (const pair of grouped.values())
    for (const bundle of bundlesOf(pair)) {
      const { text, agent } = bundleLabel(bundle.lines, bundle.to);
      Object.assign(bundle, { label: text, agent });
    }
  return [...grouped.values()];
}

function selectionLabel(pair: Pair) {
  const rows = visibleEdgeLabel(pair);
  const font = FONT_L.replace("600 ", "");
  const row = rows.length === 1 && textW(rows[0].words, font) <= 94 ? rows[0] : null;
  const count = pairCount(pair);
  const longCount = countText(count, "connection");
  const text = row?.words ?? (textW(longCount, font) <= 94 ? longCount : countText(count, "link"));
  return { text, kind: row?.kind, width: textW(text, font) + 10, height: 21 };
}

const labelMarkPoint = ({ x, y, w }: Rect): Point => ({ x: x + w - 3, y: y + 3 });
function drawLineCheckMark(edge: Element, pair: Pair, at: Point, words = lineCheckLabel(pair)) {
  if (!words) return;
  edge.setAttribute("data-unchecked", String(Math.max(1, lineUnchecked(pair).length)));
  const dot = el(
    "circle",
    {
      class: "line-check-mark",
      cx: at.x,
      cy: at.y,
      r: 2.5,
      fill: "var(--gap)",
      "aria-hidden": "true",
    },
    edge
  );
  el("title", {}, dot, words);
}

function drawQuietRoutes(
  edges: SVGElement,
  ordinary: Pair[],
  shown: Pair[],
  cards: Map<string, Rect>,
  frame: Rect | null,
  room: string | null,
  width: number,
  height: number,
  faults: string[]
) {
  if (shown === ordinary) return;
  const stable = new Set(ordinary.map((pair) => pair.key));
  const extra = shown.filter((pair) => !stable.has(pair.key));
  if (!extra.length) return;
  const routes = new Map<string, Rect[]>(),
    labels = new Map<string, Rect>();
  const runs = (path: Point[]) => path.slice(1).map((point, i) => pathBounds(path[i], point));
  const shapes = [...cards.values()];
  const blockers = [...shapes];
  if (frame) {
    const { x, y, w, h } = frame;
    blockers.push(
      { x, y, w: 0, h },
      { x: x + w, y, w: 0, h },
      { x, y, w, h: 0 },
      { x, y: y + h, w, h: 0 }
    );
  }
  for (const edge of edges.querySelectorAll<SVGGElement>(".edge[data-id]")) {
    const path = edge.querySelector("path.l")?.getAttribute("d");
    const background = edge.querySelector<SVGRectElement>("rect.lbg")?.getBBox();
    const key = edge.dataset.id!;
    if (path)
      routes.set(
        key,
        runs(
          path.split(/\s+/u).map((command) => {
            const [x, y] = command.slice(1).split(",").map(Number);
            return { x, y };
          })
        )
      );
    if (background)
      labels.set(key, {
        x: background.x,
        y: background.y,
        w: background.width,
        h: background.height,
      });
  }
  const end = (id: string) => (id === room ? frame : cards.get(id));
  for (const pair of extra) {
    const a = end(pair.a),
      b = end(pair.b);
    const interior =
      frame &&
      ((pair.a === room && viewChildren.includes(pair.b)) ||
        (pair.b === room && viewChildren.includes(pair.a)))
        ? frame
        : undefined;
    const occupied = [
      ...blockers,
      ...[...labels.values()].map(({ x, y, w, h }) => ({ x: x - 3, y: y - 3, w: w + 6, h: h + 6 })),
    ];
    const parallel = [...routes.values()].flat();
    const area = interior ?? { x: 0, y: 0, w: width, h: height };
    const full = selectionLabel(pair);
    const words = countText(pairCount(pair), "link");
    const compact = {
      text: words,
      kind: undefined,
      width: textW(words, FONT_L.replace("600 ", "")) + 10,
      height: 21,
    };
    const clear = (candidate: { rect: Rect; points: Point[] }) => {
      routes.set(pair.key, runs(candidate.points));
      labels.set(pair.key, candidate.rect);
      if (!hasSpacingFinding(shapes, frame, routes, labels, pair.key)) return true;
      routes.delete(pair.key);
      labels.delete(pair.key);
      return false;
    };
    let chosen:
      | { rect: Rect; points: Point[]; label: ReturnType<typeof selectionLabel> }
      | undefined;
    let attempts = 0;
    const accept = (path: Point[]) => {
      const options = full.text === compact.text ? [full] : [full, compact];
      for (const label of options) {
        const slot = besideRoute(
          runs(path),
          label.width,
          label.height,
          width,
          height,
          [...occupied, ...parallel],
          parallel
        );
        if (slot?.clear && within(slot.rect, area) && clear({ rect: slot.rect, points: path })) {
          chosen = { rect: slot.rect, points: path, label };
          return true;
        }
      }
      if (attempts++ < 8)
        for (const label of options) {
          const candidate = routeThroughLabel(
            path,
            label.width,
            label.height,
            area,
            occupied,
            parallel,
            true
          );
          if (candidate && clear(candidate)) {
            chosen = { ...candidate, label };
            return true;
          }
        }
      return false;
    };
    if (a && b) routeBetweenCards(a, b, width, height, occupied, interior, parallel, accept);
    if (!chosen) {
      faults.push(`no clear quiet route or label for ${pair.key}`);
      continue;
    }
    const { label } = chosen;
    const accessible = pairAccessibleLabel(pair, null);
    const edge = el(
      "g",
      {
        class: `edge quiet-route${st.focus === pair.key ? " focus" : ""}`,
        "data-id": pair.key,
        "data-kinds": lineKinds(pair),
        tabindex: 0,
        role: "button",
        "aria-label": accessible,
      },
      edges
    );
    const d = chosen.points.map(({ x, y }, i) => `${i ? "L" : "M"}${x},${y}`).join(" ");
    const { x, y, w, h } = chosen.rect;
    el("title", {}, edge, accessible);
    el("path", { class: "l", d, ...lineHeads(pair) }, edge);
    el("path", { class: "hit", d }, edge);
    el("rect", { class: "lbg", x, y, width: w, height: h, rx: 3 }, edge);
    el(
      "text",
      { x: x + 5, y: y + 14, ...(label.kind ? { "data-kind": label.kind } : {}) },
      edge,
      label.text
    );
    drawLineCheckMark(edge, pair, labelMarkPoint(chosen.rect));
    edge.addEventListener("click", (event) => {
      event.stopPropagation();
      focusSelectionGroup(pair.key);
    });
    wireLineTrace(edge, edges.ownerSVGElement!);
  }
}

function renderSelection(reason: FormReason) {
  selectionForm = true;
  visibleTree(true);
  const model = M,
    room = st.room === ROOT ? null : st.room;
  const canvas = $("canvas"),
    svg = newFlatSvg();
  const notice = $("selection-note");
  const quietInclusive = uncheckedDrawn().length ? computePairs(true, false) : [];
  const allPairs = computePairs(false, false);
  const shown = st.quiet ? computePairs(true, false) : allPairs;
  omittedPairs = shown.filter((pair) => pair.a === NOT_PLACED_YET || pair.b === NOT_PLACED_YET);
  const layoutPairs = allPairs.filter(
    (pair) => pair.a !== NOT_PLACED_YET && pair.b !== NOT_PLACED_YET
  );
  const pairs = st.quiet
    ? shown.filter((pair) => pair.a !== NOT_PLACED_YET && pair.b !== NOT_PLACED_YET)
    : layoutPairs;
  const children = viewChildren.filter((id) => id !== NOT_PLACED_YET);
  const outsideIds = viewOutside.filter((id) => id !== NOT_PLACED_YET);
  const count = new Set(
    pairs.flatMap((pair) =>
      bundlesOf(pair).flatMap((bundle) =>
        bundle.lines
          .filter((line) => st.quiet || !quietInView(line) || line.id === st.focusLine)
          .map((line) => line.id)
      )
    )
  ).size;
  notice.textContent =
    reason.normalLines > selectionLimit
      ? `Too many connections to draw at once (${count}). Click a box to see its own.`
      : `This diagram is too crowded to show its connections clearly (${count}). Click a box to see its own.`;
  if (viewChildren.includes(NOT_PLACED_YET) || viewOutside.includes(NOT_PLACED_YET)) {
    appendDiagramOverflow(notice, [NOT_PLACED_YET], omittedPairs, false);
  }
  notice.hidden = false;
  const { width, height } = layoutViewport();
  const row = st.focusLine ? M.lines.find((line) => line.id === st.focusLine) : undefined;
  const focused =
    row &&
    pairs.find((pair) =>
      bundlesOf(pair).some((bundle) => bundle.lines.some((line) => line.id === row.id))
    );
  if (focused) st.focus = focused.key;
  const source = focused
    ? focused.a === room
      ? focused.b
      : focused.a
    : st.sel && (children.includes(st.sel) || outsideIds.includes(st.sel))
      ? st.sel
      : null;
  const contacts = new Map<string, string[]>();
  for (const { a, b } of layoutPairs) {
    for (const [from, to] of [
      [a, b],
      [b, a],
    ]) {
      const others = contacts.get(from) ?? [];
      others.push(to);
      contacts.set(from, others);
    }
  }
  const sectionsByCard = new Map<string, string>();
  const childSet = new Set(children);
  const showInsideGroup =
    room !== null &&
    [...contacts.values()].some(
      (targets) => targets.length > selectionLimit && targets.some((target) => childSet.has(target))
    );
  const insideGroup = showInsideGroup ? "@selection:inside" : null;
  if (insideGroup) {
    viewGroups.set(insideGroup, { name: "Parts inside this view", outside: children });
    for (const child of children) sectionsByCard.set(child, insideGroup);
  }
  const outside = new Set(outsideIds);
  const directions = new Map<string, Set<"in" | "out" | "undirected">>();
  for (const pair of layoutPairs)
    for (const bundle of bundlesOf(pair)) {
      const outsideFrom = outside.has(bundle.from);
      const id = outsideFrom ? bundle.from : bundle.to;
      if (!outside.has(id)) continue;
      const set = directions.get(id) ?? new Set();
      set.add(bundle.undirected ? "undirected" : outsideFrom ? "in" : "out");
      directions.set(id, set);
    }
  const sectionFor = (id: string) => {
    const dir = directions.get(id);
    if (!dir || dir.has("undirected")) return "bottom";
    if (dir.has("in") && dir.has("out")) return "both";
    return dir.has("in") ? "left" : "right";
  };
  const unmeasuredSections: { id: string; name: string; members: string[] }[] = (
    [
      ["left", "Callers"],
      ["right", "Parts used here"],
      ["both", "Connections both ways"],
      ["bottom", "Other neighbours"],
    ] as const
  ).flatMap(([side, name]) => {
    const members = outsideIds.filter((id) => !viewQuietOutside.has(id) && sectionFor(id) === side);
    if (!members.length) return [];
    const id = `@selection:${side}`;
    for (const member of members) sectionsByCard.set(member, id);
    viewGroups.set(id, { name, outside: members });
    return [{ id, name, members }];
  });
  let childIds = children;
  if (room === null && childIds.length) {
    const id = "@selection:inside";
    for (const child of childIds) sectionsByCard.set(child, id);
    viewGroups.set(id, { name: "Parts", outside: childIds });
    unmeasuredSections.unshift({ id, name: "Parts", members: childIds });
    childIds = [];
  }
  const crate =
    room &&
    [...boxViews().path(room)].reverse().find((id) => D.crateKinds?.includes(M.nodes[id]?.kind));
  const prefix = crate ? `${nm(crate)}::` : "";
  const shortName = (id: string) => {
    const name = nm(id);
    return prefix && name.startsWith(prefix) && name.length > prefix.length
      ? name.slice(prefix.length)
      : name;
  };
  const names = new Map(
    [...children, ...outsideIds].map((id) => {
      const name = shortName(id),
        text = visibleTitle(id, name),
        font = cardFont(id);
      const parts = selectionNameParts(name);
      if (text !== name) parts[0] = `▸ ${parts[0]}`;
      const title: { text: string; font: string; parts: string[]; lines: string[] } = {
        text,
        font,
        parts,
        lines: [],
      };
      return [id, title] as const;
    })
  );
  const minimumWidth = Math.max(
    0,
    ...[...names.values()].flatMap(({ parts, font }) =>
      parts.map((part) => textW(part.trimEnd(), font) + 29)
    )
  );
  const title = room ? shortName(room) : "";
  const frameFont = room ? cardFont(room) : FONT_B;
  const frameParts = selectionNameParts(title);
  const layoutWidth = Math.max(
    width,
    ...frameParts.map((part) => textW(part.trimEnd(), frameFont) + 48)
  );
  const { cardWidth, frameWidth } = selectionViewDimensions(layoutWidth, minimumWidth);
  const cardSize = (id: string) => {
    const description = cardDescription(id);
    const notes = [
      ...(description ? [description] : []),
      ...visibleCardBadges(id).map((badge) => badge.words),
    ];
    const name = names.get(id)!;
    name.lines = wrapSelectionName(name.parts, cardWidth - 27, name.font);
    const h =
      15 +
      name.lines.length * 17 +
      notes.reduce((sum, note) => sum + viewWords(note, cardWidth - 16, FONT_S).length * 15, 0);
    return { id, h };
  };
  const selectionCards = childIds.map(cardSize);
  const sections = unmeasuredSections.map(({ id, name, members }) => ({
    id,
    name,
    cards: members.map(cardSize),
  }));
  const frameMark = room ? viewMark(room, true) : undefined;
  const frameBadges = room ? [...drawingHooks.boxBadges(room, true)] : [];
  const titleLines = wrapSelectionName(frameParts, frameWidth - 22, frameFont);
  const badgeLines = frameBadges.map((words) => viewWords(words, frameWidth - 22, FONT_S));
  const headingHeight =
    17 + 17 * titleLines.length + badgeLines.reduce((sum, lines) => sum + 15 * lines.length, 0);
  const picture = layoutSelectionView({
    width: layoutWidth,
    height,
    room,
    children: selectionCards,
    minimumWidth,
    insideGroup,
    sections,
    headingHeight,
    frameEndpoint: room !== null && contacts.has(room),
  });
  const quietMembers = outsideIds.filter((id) => viewQuietOutside.has(id));
  if (quietMembers.length) {
    const id = "@selection:quiet",
      name = "Quiet lines";
    viewGroups.set(id, { name, outside: quietMembers });
    for (const member of quietMembers) sectionsByCard.set(member, id);
    const tail = layoutSelectionView({
      width: picture.width,
      height: 0,
      room: null,
      children: [],
      minimumWidth,
      insideGroup: null,
      frameEndpoint: false,
      sections: [{ id, name, cards: quietMembers.map(cardSize) }],
      headingHeight: 0,
    });
    for (const [key, rect] of tail.cards)
      picture.cards.set(key, { ...rect, y: rect.y + picture.height });
    for (const [key, rect] of tail.sections)
      picture.sections.set(key, { ...rect, y: rect.y + picture.height });
    picture.height += tail.height;
  }
  const incidentToSource = (candidates: Pair[]) =>
    source
      ? focused
        ? [focused]
        : candidates.filter((pair) => pair.a === source || pair.b === source)
      : [];
  const normalIncident = incidentToSource(layoutPairs);
  const grouped = normalIncident.length > selectionLimit;
  const drawnPairs = source
    ? groupedSelectionPairs(normalIncident, source, sectionsByCard, room, grouped)
    : [];
  const shownPairs =
    source && st.quiet
      ? groupedSelectionPairs(incidentToSource(pairs), source, sectionsByCard, room, grouped)
      : drawnPairs;
  setUncheckedByLine(
    source
      ? groupedSelectionPairs(
          incidentToSource(quietInclusive),
          source,
          sectionsByCard,
          room,
          grouped
        )
      : []
  );
  lastPairs = shownPairs;
  if (st.focus && !st.focusLine && !shownPairs.some((pair) => pair.key === st.focus)) {
    st.focus = null;
    if (!applyingHash) frame.publishView(stateHash(), false);
  }
  selectionGroups = grouped ? shownPairs : [];
  const { pin, scrollTop } = prepareDrawing(
    model,
    room,
    svg,
    canvas,
    picture.width,
    picture.height
  );
  svg.dataset.viewForm = "selection";
  if (picture.frame && room) {
    const { x, y, w, h } = picture.frame;
    const frame = el(
      "g",
      { class: "view-frame-group", ...(frameMark ? { "data-mark": frameMark.change } : {}) },
      svg
    );
    el("rect", { class: "view-frame", "data-id": room, x, y, width: w, height: h, rx: 10 }, frame);
    el("title", {}, frame, [title, frameMark?.words].filter(Boolean).join(". "));
    const name = el(
      "text",
      {
        class: `view-frame-name${frameFont === FONT_B_AGENT ? " agent" : ""}`,
        x: x + 10,
        y: y + 18,
      },
      frame
    );
    drawWrappedText(name, title, titleLines, x + 10, 17);
    let baseline = y + 18 + titleLines.length * 17;
    for (const [index, lines] of badgeLines.entries()) {
      drawBoxBadge(frame, room, { words: frameBadges[index] }, x + 10, baseline, lines);
      baseline += 15 * lines.length;
    }
    if (picture.height > height) {
      const pinned = el(
        "svg",
        {
          width: picture.width,
          height: headingHeight,
          viewBox: `0 ${y} ${picture.width} ${headingHeight}`,
        },
        pin
      );
      el(
        "rect",
        { class: "pinned-frame-background", x, y, width: w, height: headingHeight },
        pinned
      );
      for (const text of frame.querySelectorAll(":scope > text"))
        pinned.append(text.cloneNode(true));
      pin.dataset.frameTop = String(y);
    }
  }
  for (const [id, { x, y, w, h }] of picture.sections) {
    const title = nm(id);
    const group = el(
      "g",
      {
        class: "node selection-heading",
        "data-id": id,
        "data-sector": "section",
        "aria-label": title,
      },
      svg
    );
    el("rect", { class: "box", x, y, width: w, height: h, rx: 4 }, group);
    const name = el("text", { class: "name", x: x + 8, y: y + 18 }, group);
    drawWrappedText(name, title, viewWords(title, w - 16, FONT_B), x + 8, 17);
  }
  const faults: string[] = [];
  const edges = el("g", { class: "edges" }, svg);
  if (source) {
    const entries = drawnPairs.map((pair) => {
      const mark = drawingHooks.lineMark(
        pair.key,
        bundlesOf(pair).flatMap((bundle) => bundle.lines.map((line) => line.id))
      );
      return { pair, mark, label: selectionLabel(pair) };
    });
    const { routes, labelBoxes } = routeSelectionView(
      picture,
      source,
      entries.map(({ pair, label }) => ({
        key: pair.key,
        from: pair.a,
        to: pair.b,
        labelWidth: label.width,
        labelHeight: label.height,
      }))
    );
    for (const { pair, label, mark } of entries) {
      const path = routes.get(pair.key),
        rect = labelBoxes.get(pair.key);
      if (!path?.length || !rect) {
        faults.push(`no labeled route for ${pair.key}`);
        continue;
      }
      const accessible = pairAccessibleLabel(pair, mark);
      const edge = el(
        "g",
        {
          class: `edge${st.focus === pair.key ? " focus" : ""}`,
          "data-id": pair.key,
          tabindex: 0,
          role: "button",
          "aria-label": accessible,
          ...(mark ? { "data-mark": mark } : {}),
        },
        edges
      );
      el("title", {}, edge, accessible);
      const d = path.map(({ x, y }, i) => `${i ? "L" : "M"}${x},${y}`).join(" ");
      el("path", { class: "l", d, ...lineHeads(pair) }, edge);
      el("path", { class: "hit", d }, edge);
      el(
        "rect",
        { class: "lbg", x: rect.x, y: rect.y, width: rect.w, height: rect.h, rx: 3 },
        edge
      );
      el(
        "text",
        { x: rect.x + 5, y: rect.y + 14, ...(label.kind ? { "data-kind": label.kind } : {}) },
        edge,
        label.text
      );
      drawLineCheckMark(edge, pair, labelMarkPoint(rect));
      const focus = (event: Event) => {
        event.stopPropagation();
        focusSelectionGroup(pair.key);
      };
      edge.addEventListener("click", focus);
    }
  }
  if (source && st.quiet) {
    drawQuietRoutes(
      edges,
      drawnPairs,
      shownPairs,
      new Map([...picture.cards, ...picture.sections]),
      picture.frame,
      room,
      picture.width,
      picture.height,
      faults
    );
  }
  const boxes = el("g", { class: "nodes" }, svg);
  const related = new Set(shownPairs.flatMap((pair) => [pair.a, pair.b]));
  for (const [id, rect] of picture.cards) {
    drawViewCard(boxes, id, rect, undefined, names.get(id));
    if (id === source) boxes.lastElementChild?.classList.add("sel");
    else if (source && !related.has(id)) boxes.lastElementChild?.classList.add("dimmed");
  }
  canvas.scrollTop = scrollTop;
  syncPinnedFrame();
  refreshSearch();
  updateBar();
  const renderedLines = edges.childElementCount;
  (window as any).__check = {
    faults,
    boxes: picture.cards.size + picture.sections.size,
    lines: renderedLines,
    over: [],
    moved: null,
    at: performance.now(),
    ...reason,
    selectionCount: count,
    selection: { count, selected: source, grouped },
  };
}

function focusSelectionGroup(key: string) {
  st.focus = st.focus === key ? null : key;
  st.focusLine = null;
  commit();
  void render().then(showPanel);
}

function crossingsWith(points: Point[], others: Rect[]) {
  let n = 0;
  for (let i = 1; i < points.length; i++) {
    const run = pathBounds(points[i - 1], points[i]);
    for (const other of others) {
      const [v, h] =
        run.w === 0 && other.h === 0
          ? [run, other]
          : run.h === 0 && other.w === 0
            ? [other, run]
            : [null, null];
      if (v && h && v.x > h.x && v.x < h.x + h.w && h.y > v.y && h.y < v.y + v.h) n++;
    }
  }
  return n;
}
function passesUnder(rect: Rect, points: Point[]) {
  return points.slice(1).some((p, i) => {
    const a = points[i],
      vertical = Math.abs(a.x - p.x) < 0.01;
    return under(rect, {
      key: "",
      vertical,
      at: vertical ? a.x : a.y,
      low: Math.min(vertical ? a.y : a.x, vertical ? p.y : p.x),
      high: Math.max(vertical ? a.y : a.x, vertical ? p.y : p.x),
    });
  });
}
function pathBounds(a: Point, b: Point): Rect {
  return {
    x: Math.min(a.x, b.x),
    y: Math.min(a.y, b.y),
    w: Math.abs(a.x - b.x),
    h: Math.abs(a.y - b.y),
  };
}

function besideRoute(
  route: Rect[],
  w: number,
  h: number,
  width: number,
  height: number,
  blocked: Rect[],
  otherRoutes: Rect[]
) {
  const clear = (rect: Rect) => !otherRoutes.some((other) => touches(rect, other, labelClearance));
  const adjacent = labelSlots(route, w, h, width, height, [...blocked, ...route], false);
  const first = adjacent.next().value ?? null;
  if (first && clear(first)) return { rect: first, clear: true };

  let inline: Rect | null = null;
  for (const rect of labelSlots(route, w, h, width, height, blocked, true)) {
    if (clear(rect)) return { rect, clear: true };
    inline ??= rect;
  }
  for (const rect of adjacent) if (clear(rect)) return { rect, clear: true };
  const rect = first ?? inline;
  return rect ? { rect, clear: false } : null;
}

function onRoute(
  route: Rect[],
  w: number,
  h: number,
  width: number,
  height: number,
  blocked: Rect[],
  otherRoutes: Rect[]
): Rect | null {
  const margin = 6;
  const segments = [...route].sort((a, b) => b.w + b.h - a.w - a.h);
  for (const inset of [false, true])
    for (const line of segments) {
      const horizontal = line.w > 0;
      const length = horizontal ? line.w : line.h,
        span = horizontal ? w : h;
      if (length < span + 2 * margin) continue;
      const origin = horizontal ? line.x : line.y;
      const center = origin + (length - span) / 2,
        radius = (length - span) / 2 - margin;
      for (const across of acrossRun(horizontal ? h : w).slice(
        inset ? 1 : 0,
        inset ? undefined : 1
      ))
        for (let shift = 0; shift <= radius; shift += 4)
          for (const start of shift ? [center - shift, center + shift] : [center]) {
            const rect = horizontal
              ? { x: start, y: line.y - across, w, h }
              : { x: line.x - across, y: start, w, h };
            if (rect.x < 1 || rect.y < 1 || rect.x + w > width - 1 || rect.y + h > height - 1)
              continue;
            if (blocked.some((box) => touches(rect, box, 1))) continue;
            if (route.some((other) => other !== line && touches(rect, other, 0))) continue;
            if (otherRoutes.some((other) => touches(rect, other, labelClearance))) continue;
            return rect;
          }
    }
  return null;
}
function* labelSlots(
  route: Rect[],
  w: number,
  h: number,
  width: number,
  height: number,
  blocked: Rect[],
  inline: boolean
): Generator<Rect, void> {
  const segments = [...route].sort((a, b) => b.w + b.h - a.w - a.h);
  const gap = 2;
  const fits = (rect: Rect) =>
    rect.x >= 1 &&
    rect.y >= 1 &&
    rect.x + w <= width - 1 &&
    rect.y + h <= height - 1 &&
    !blocked.some((box) => touches(rect, box, 1));
  for (const line of segments) {
    const horizontal = line.w > 0;
    const length = horizontal ? line.w : line.h;
    if (length < 5) continue;
    const span = horizontal ? w : h;
    const origin = horizontal ? line.x : line.y;
    const center = origin + (length - span) / 2;
    const radius = (length + span) / 2 - 5;
    for (let shift = 0; shift <= radius; shift += 5) {
      for (const start of shift ? [center - shift, center + shift] : [center]) {
        const positions = inline
          ? [0.5, 0.15, 0.85].map((fraction) => -fraction * (horizontal ? h : w))
          : horizontal
            ? [-h - gap, gap]
            : [-w - gap, gap];
        const candidates = positions.map((offset) =>
          horizontal
            ? { x: start, y: line.y + offset, w, h }
            : { x: line.x + offset, y: start, w, h }
        );
        for (const rect of candidates) if (fits(rect)) yield rect;
      }
    }
  }
}

function routePastLabel(
  route: Point[],
  { w, h }: { w: number; h: number },
  area: Rect,
  boxes: Rect[],
  foreign: Rect[],
  clear: boolean
) {
  const occupied = [...boxes, ...foreign, ...route.slice(1).map((p, i) => pathBounds(route[i], p))];
  let best: { rect: Rect; points: Point[]; crossings: number } | null = null;
  for (let offset = 8; offset <= 200; offset += 8) {
    for (let i = 1; i < route.length; i++) {
      const a = route[i - 1],
        b = route[i];
      const horizontal = a.y === b.y;
      const from = horizontal ? a.x : a.y,
        to = horizontal ? b.x : b.y;
      const length = Math.abs(from - to);
      if (length < 12) continue;
      const axis = horizontal ? a.y : a.x;
      const point = (parallel: number, normal: number) =>
        horizontal ? { x: parallel, y: normal } : { x: normal, y: parallel };
      const direction = Math.sign(to - from);
      const centers = [(from + to) / 2];
      for (let center = Math.min(from, to) + 10; center <= Math.max(from, to) - 10; center += 12)
        centers.push(center);
      for (const center of centers) {
        const start = center - 4 * direction,
          end = center + 4 * direction;
        for (const side of [-1, 1]) {
          const lane = axis + side * offset;
          const points = [
            point(start, axis),
            point(start, lane),
            point(end, lane),
            point(end, axis),
          ];
          const bends = points.slice(1).map((p, j) => pathBounds(points[j], p));
          if (
            bends.some((bend) => !within(bend, area) || boxes.some((box) => touches(bend, box, 3)))
          )
            continue;
          if (clear && bends.some((bend) => foreign.some((other) => closeParallel(bend, other))))
            continue;
          const crossings = bends.reduce(
            (sum, bend) => sum + foreign.filter((line) => touches(bend, line, 1)).length,
            0
          );
          if (best && crossings >= best.crossings) continue;
          for (const alignment of [0.5, 0.15, 0.85])
            for (const face of [side, -side]) {
              const rect = horizontal
                ? { x: center - w * alignment, y: lane + (face < 0 ? -h - 2 : 2), w, h }
                : { x: lane + (face < 0 ? -w - 2 : 2), y: center - h * alignment, w, h };
              if (!within(rect, area) || occupied.some((box) => touches(rect, box, 1))) continue;
              if (bends.some((bend) => touches(rect, bend, 1))) continue;
              if (clear && foreign.some((other) => touches(rect, other, labelClearance))) continue;
              best = {
                rect,
                points: [...route.slice(0, i), ...points, ...route.slice(i)],
                crossings,
              };
              if (!crossings) return best;
              break;
            }
        }
      }
    }
  }
  return best;
}

function drawViewCard(
  parent: Element,
  id: string,
  { x, y, w, h }: Rect,
  endpoint?: string,
  titleLayout?: { text: string; lines: string[] },
  fixedHeight = false
) {
  const node = M.nodes[id],
    name = nm(id),
    outside = viewSide.get(id),
    members = membersOf(id);
  const mark = viewMark(id, titleLayout !== undefined),
    badges = badgeLines(id, false);
  const description = cardDescription(id),
    gap = node ? boxGap(node) : heldText(id);
  const words = titleLayout?.text ?? visibleTitle(id),
    font = cardFont(id);
  const group = el(
    "g",
    {
      class: `node closed ${node?.division || !node ? "part" : "fact"}${st.sel === id ? " sel" : ""}${outside ? " outside-node" : ""}`,
      "data-id": id,
      "data-sector": outside ? "outside" : "inside",
      ...(outside ? { "data-side": outside } : {}),
      ...(members ? { "data-members": JSON.stringify(members) } : {}),
      ...(mark ? { "data-mark": mark.change } : {}),
      tabindex: 0,
      role: "button",
      "aria-label": [name, mark?.words].filter(Boolean).join(". "),
    },
    parent
  );
  if (parent instanceof SVGElement && parent.ownerSVGElement)
    wireBoxTrace(group, parent.ownerSVGElement);
  const quiet = quietLines.get(id);
  const quietCount = st.quiet && quiet ? countText(quiet.count, "quiet connection") : "";
  const counts = [
    gap,
    quietCount,
    ...badges.filter((badge) => badge.hidden && !badge.shown).map((badge) => badge.words),
    insideCount.get(id) ? `${countText(insideCount.get(id)!, "connection")} inside` : "",
  ]
    .filter(Boolean)
    .join(". ");
  el(
    "title",
    {},
    group,
    [
      comparison?.fullBoxName(id) ?? name,
      mark?.words,
      description,
      endpoint,
      counts,
      ...badges.filter((badge) => !badge.hidden || badge.shown).map((badge) => badge.words),
    ]
      .filter(Boolean)
      .join("\n")
  );
  const canOpen = !!(node?.children.length || boxViews().group(id));
  if (canOpen)
    el("rect", { x: x + 3, y: y + 3, width: w, height: h, rx: 1, class: "box-slab" }, group);
  el("rect", { x, y, width: w, height: h, rx: 1, class: "box" }, group);
  if (counts) {
    const info = el("g", { class: "box-detail-mark", "aria-label": counts }, group);
    el("title", {}, info, counts);
    el("circle", { cx: x + w - 10, cy: y + 11, r: 5 }, info);
    el("text", { x: x + w - 10, y: y + 14, "text-anchor": "middle" }, info, "i");
  }
  const titleWidth = w - 27;
  const lastBaseline = fixedHeight ? y + h - 4 : Infinity;
  const titleLines =
    titleLayout?.lines ?? viewWords(words, titleWidth, font, Math.floor((lastBaseline - y) / 17));
  const title = el(
    "text",
    {
      x: x + 8,
      y: y + 17,
      class: `name${font === FONT_B_AGENT ? " agent" : ""}`,
      "data-full-text": name,
    },
    group
  );
  drawWrappedText(title, words, titleLines, x + 8, 17);
  let baseline = y + 17 + titleLines.length * 17;
  const notes: BoxBadge[] = [
    ...(description ? [{ words: description, description: true }] : []),
    ...(endpoint ? [{ words: endpoint }] : []),
    ...visibleCardBadges(id),
  ];
  for (const badge of notes) {
    if (baseline > lastBaseline) break;
    const lines = viewWords(
      badge.words,
      w - 16,
      FONT_S,
      Math.floor((lastBaseline - baseline) / 15) + 1
    );
    drawBoxBadge(group, id, badge, x + 8, baseline, lines);
    baseline += lines.length * 15;
  }
  group.addEventListener("click", (event) => {
    event.stopPropagation();
    clickBox(id, event as MouseEvent);
  });
  group.addEventListener("dblclick", (event) => {
    event.stopPropagation();
    const g = boxViews().group(id);
    if (g || (!st.edit && node?.children.length)) void goToRoom(g ? id : openingRoom(id), null);
  });
  if (st.edit && node)
    group.addEventListener("mousedown", (event) => startDrag(event as MouseEvent, id));
}
function drawWrappedText(element: Element, text: string, lines: string[], x: number, step: number) {
  const words = text.trim().replace(/\s+/g, " ");
  let at = 0;
  for (const [index, line] of lines.entries()) {
    const space = index > 0 && words[at] === " " ? " " : "";
    el("tspan", { x, dy: index ? step : 0 }, element, space + line);
    at += space.length + line.length;
  }
}

function viewShort(text: string, width: number, font: string): string {
  if (textW(text, font) <= width) return text;
  let end = text.length;
  while (end && textW(`${text.slice(0, end)}…`, font) > width) end--;
  return `${text.slice(0, end).trimEnd()}…`;
}
function viewWords(text: string, width: number, font: string, limit = Infinity): string[] {
  const lines: string[] = [];
  let line = "";
  for (const word of text.split(/\s+/)) {
    const next = line ? `${line} ${word}` : word;
    if (line && textW(next, font) > width) {
      lines.push(line);
      line = word;
    } else line = next;
    while (textW(line, font) > width) {
      const clipped = viewShort(line, width, font).slice(0, -1);
      if (!clipped) break;
      lines.push(clipped);
      line = line.slice(clipped.length);
    }
  }
  if (line) lines.push(line);
  if (lines.length > limit) {
    lines.length = Math.max(0, limit);
    if (lines.length) lines[lines.length - 1] = viewShort(`${lines.at(-1)}…`, width, font);
  }
  return lines;
}

const entries = new WeakMap<ViewModel, string>();
function entryRoom(): string {
  const cached = entries.get(M);
  if (cached) return cached;
  const chosen = D.firstRoom;
  if (
    chosen &&
    Object.hasOwn(M.nodes, chosen) &&
    (chosen === ROOT || M.nodes[chosen].children.length)
  ) {
    entries.set(M, chosen);
    return chosen;
  }
  let room = openingRoom(ROOT);
  if (D.openLargestTopPart) {
    const size = (id: string): number =>
      1 + M.nodes[id].children.reduce((n, child) => n + size(child), 0);
    const tops = M.nodes[ROOT].children
      .map((id) => ({ id, count: size(id) }))
      .sort((a, b) => b.count - a.count);
    const main = tops[0];
    if (
      main &&
      main.count >= Math.max(5, 2 * (tops[1]?.count ?? 0)) &&
      M.nodes[main.id].division &&
      M.nodes[main.id].children.length
    )
      room = main.id;
  }
  entries.set(M, room);
  return room;
}
function openingRoom(id: string): string {
  const node = M.nodes[id];
  if (!node?.division) return id;
  const [only] = node.children;
  return node.children.length === 1 && M.nodes[only].children.length ? openingRoom(only) : id;
}
function clickBox(id: string, _event?: MouseEvent) {
  if (dragMoved) return;
  if (selectionForm && !st.edit && (viewChildren.includes(id) || viewOutside.includes(id))) {
    st.sel = st.sel === id ? null : id;
    st.focus = st.focusLine = null;
    commit();
    void render().then(showPanel);
    return;
  }
  if (viewGroups.has(id)) {
    void goToRoom(st.room, id);
    return;
  }
  const node = M.nodes[id];
  const group = boxViews().group(id);
  if (!node && !group) return;
  const openable = !!(group || (!st.edit && node?.children.length));
  if (openable && st.sel === id) {
    const room = group ? id : openingRoom(id);
    void goToRoom(room, null);
    return;
  }
  st.sel = id;
  st.focus = st.focusLine = null;
  commit();
  const svg = $("svg");
  for (const n of svg.querySelectorAll("g.node.sel")) n.classList.remove("sel");
  svg.querySelector(`g.node[data-id="${CSS.escape(id)}"]`)?.classList.add("sel");
  for (const e of svg.querySelectorAll("g.edge.focus")) e.classList.remove("focus");
  retrace(svg);
  railHandle?.highlightBox(id);
  showPanel();
}
function goToRoom(
  room: string,
  sel: string | null,
  showSource = false,
  from: ViewLocation | null = null
) {
  const wasStack = st.stack;
  armHoverGate(wasStack ? 540 : 320);
  const oldDepth = lastFlatDepth;
  const newDepth = Math.max(0, boxViews().path(room).length - 1);
  st.stack = false;
  st.room = room;
  st.sel = sel;
  st.focus = st.focusLine = null;
  lastFlatDepth = newDepth;
  commit(from);
  return render().then(() => {
    showPanel(showSource);
    if (wasStack) runTurnToFlatMorph($("canvas"), $("stack-rail"), null);
    else if (newDepth !== oldDepth)
      animateDepthStep($("stage"), newDepth > oldDepth ? "down" : "up");
  });
}
function showViewPath() {
  const bar = $("viewpath");
  bar.dataset.view = st.room === ROOT ? "" : st.room;
  const path = boxViews().path(st.room);
  bar.dataset.path = path.filter((id) => id !== ROOT).join(" ");
  const links = $("view-path-links");
  links.replaceChildren();
  for (const id of path) {
    if (id !== ROOT) {
      const sep = document.createElement("span");
      sep.className = "vp-sep";
      sep.textContent = " › ";
      links.append(sep);
    }
    const button = document.createElement("button");
    button.textContent = viewName(id);
    button.dataset.viewTarget = id;
    if (id === st.room) button.setAttribute("aria-current", "location");
    button.onclick = () => {
      void goToRoom(
        id,
        id === ROOT || id === entryRoom() ? null : M.nodes[id] ? id : boxViews().outerScope(id)
      );
    };
    links.append(button);
  }
  const topPath = $("top-path");
  topPath.replaceChildren();
  const stkBtn = document.createElement("button");
  stkBtn.type = "button";
  stkBtn.textContent = "3D Stack";
  stkBtn.onclick = () => returnToStack();
  topPath.append(stkBtn);
  for (const id of path) {
    topPath.append(document.createTextNode(" › "));
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = viewName(id);
    if (id === st.room) b.setAttribute("aria-current", "location");
    b.onclick = () =>
      void goToRoom(
        id,
        id === ROOT || id === entryRoom() ? null : M.nodes[id] ? id : boxViews().outerScope(id)
      );
    topPath.append(b);
  }
  showViewJump();
  if (phoneWidth.matches) topPath.scrollLeft = topPath.scrollWidth;
  else showArrowKey(bar, links, $("view-jump"));
}
function showArrowKey(bar: HTMLElement, links: HTMLElement, jump: HTMLElement) {
  const signKey = uncheckedDrawn().length ? document.createElement("div") : null;
  if (!D.arrowKey && !signKey) return;
  const key = document.createElement("span");
  key.id = "arrow-key";
  const words = document.createElement("span");
  const sentences = D.arrowKey ? (D.arrowKey.match(/[^.!?]+[.!?]*\s*/g) ?? [D.arrowKey]) : [];
  if (D.arrowKey) {
    key.title = D.arrowKey;
    key.innerHTML = `<svg width="26" height="10" viewBox="0 0 26 10" aria-hidden="true"><path d="M1,5 L22,5" stroke="#57606a" stroke-width="1.3"/><path d="M17,1 L25,5 L17,9 z" fill="#57606a"/></svg>`;
    for (const sentence of sentences) {
      const line = document.createElement("span");
      line.textContent = sentence.trim();
      line.style.overflow = "visible";
      line.style.overflowX = "clip";
      words.append(line);
    }
    key.append(words);
  }
  if (signKey) {
    signKey.dataset.uncheckedKey = "";
    signKey.innerHTML = uncheckedKeyHtml;
    key.title = [D.arrowKey, signKey.textContent].filter(Boolean).join(" ");
    key.append(signKey);
  }
  links.append(key);
  const top = bar.getBoundingClientRect().top;
  const height = jump.clientHeight ? jump.getBoundingClientRect().top - top : bar.clientHeight;
  const pitch = Math.min(13, Math.floor((2 * height) / (sentences.length || 3)) / 2);
  const linkBounds = links.getBoundingClientRect();
  const linksCenter = linkBounds.top + linkBounds.height / 2;
  key.style.marginTop = `${top + height / 2 - linksCenter}px`;
  key.style.lineHeight = `${pitch}px`;
  if (pitch < 10) key.style.fontSize = "9px";
  key.style.alignItems = "flex-start";
  key.style.overflow = "visible";
  key.style.overflowX = "clip";
  const arrow = key.querySelector("svg");
  if (arrow) arrow.style.marginTop = `${(pitch - 10) / 2}px`;
  const rightmost = Math.max(
    0,
    ...[...links.querySelectorAll<HTMLButtonElement>(":scope > button")].map(
      (button) => button.offsetLeft + button.offsetWidth
    )
  );
  const room = links.clientWidth - rightmost - 24;
  if (signKey) {
    const lines = Math.max(1, Math.floor(height / pitch));
    signKey.style.cssText = `flex:none;white-space:nowrap;width:max-content;overflow:hidden;line-height:${pitch}px`;
    let width = Math.ceil(signKey.scrollWidth / lines);
    signKey.style.whiteSpace = "normal";
    do {
      width += 4;
      signKey.style.width = `${width}px`;
    } while (signKey.scrollHeight > lines * pitch + 1 && width < room);
    if (D.arrowKey && room < width + 166) {
      key.querySelector("svg")?.remove();
      words.remove();
    }
    if (room < width + 6) key.remove();
    else key.style.maxWidth = `${room}px`;
    return;
  }
  if (room < 160) key.remove();
  else key.style.maxWidth = `${room}px`;
}
function showHiddenLines(id: string) {
  if (!quietLines.has(id) || st.quiet) return;
  toggleQuiet();
}

function omittedEvidence(): string {
  const held = (D.heldConnectionNotes ?? []).map((note) =>
    typeof note === "string"
      ? `<li>${esc(note)}</li>`
      : `<li data-missing-group><strong>${esc(note.title)}</strong>${panelList(
          note.entries.map((entry) => `<li>${esc(entry)}</li>`),
          "entry",
          undefined,
          "entries"
        )}</li>`
  );
  const missing = (D.knownMissing ?? []).map((item, i) => {
    const ctx = `missing${i}`;
    const cites = item.cites?.length
      ? panelList(
          item.cites.map((cite) => `<li>${citeHtml(cite, ctx)}</li>`),
          "source"
        ) + `<div id="${ctx}"></div>`
      : "";
    return `<li data-known-missing>${esc(groupHex(item.say))}${cites}</li>`;
  });
  const signals = (D.signalsNotDrawn ?? []).map((signal, i) => {
    const ctx = `omitted-signal${i}`;
    const names = `${nm(signal.from)} → ${nm(signal.to)} · channel ${signal.channel} · ${countText(signal.sites, "site")}`;
    const reasons = panelRows(
      signal.why.map((reason) => `<p>${esc(reason)}</p>`),
      "reason"
    );
    const entries = signal.entries.map(
      (entry) =>
        `<li>${esc(entry.what ?? entry.why ?? "")}${entry.at ? ` ${citeHtml(entry.at, ctx)}` : ""}</li>`
    );
    return `<li>${panelDetails(esc(names), `${reasons}${panelList(entries, "entry", undefined, "entries")}<div id="${ctx}"></div>`, `data-omitted-signal="${esc(signal.row)}"`)}</li>`;
  });
  const missingRows = [...held, ...missing];
  const heldText =
    held.length === 1
      ? "the note on what is left out on purpose"
      : `${held.length.toLocaleString()} notes on what is left out on purpose`;
  const summary = missing.length
    ? `Show the ${countText(missing.length, "connection")} we know ${missing.length === 1 ? "is" : "are"} missing${held.length ? ` and ${heldText}` : ""}`
    : `Show ${heldText}`;
  const notes = missingRows.length
    ? panelDetails(summary, `<ul>${missingRows.join("")}</ul>`, "data-list-fold data-missing-notes")
    : "";
  return (
    (notes
      ? `<h4 id="known-missing" tabindex="-1">Connections we know are missing</h4>${notes}`
      : "") +
    (signals.length ? `<h4>Signals that are not drawn</h4>${panelList(signals, "signal")}` : "")
  );
}

function updateBar() {
  const bar = $("bar");
  const mine = D.held.filter((row) => !row.other),
    others = D.held.filter((row) => row.other);
  const nMine = mine.length,
    nOthers = others.length;
  const np = M.notPlaced.filter((x) => x.pieces);
  const omitted = np.reduce((sum, group) => sum + group.pieces, 0);
  const q = [...quietHidden.entries()];
  const quietTotal = q.reduce((total, [, n]) => total + n, 0);
  const quietKinds = [
    ...new Set(
      D.kinds
        .filter((kind) => kind.quiet && kind.passed)
        .map((kind) => D.quietNames?.[kind.kind] ?? plainKind(kind))
    ),
  ];
  const quietWords = `Quiet lines are usually hidden to keep the picture readable. They include ${joinNames(quietKinds)}.`;
  $("notshown").textContent = `What is not shown ${bar.hidden ? "▾" : "▴"}`;
  const quietButton = $("quiet-lines") as HTMLButtonElement;
  quietButton.hidden = !D.kinds.some((kind) => kind.quiet && kind.passed);
  quietButton.textContent = st.quiet ? "Hide quiet lines" : "Show quiet lines";
  quietButton.title = quietKinds.length ? quietWords : "";
  quietButton.onclick = toggleQuiet;
  if (bar.hidden) return;
  bar.innerHTML = `<button class="x" id="barx" title="Close">×</button>
    ${
      heldSplit()
        ? `<h4>Not shown: ${esc(heldSplit())} (${esc(countText(nMine, `${heldNoun()} connection`))})</h4>
    <div class="src">They have not passed their checks on this build. Each closed box counts those that touch it or a box inside it.</div>`
        : `<h4>${nMine.toLocaleString()} more ${esc(heldNoun())}, not shown: not yet checked, or a check found errors</h4>
    <div class="src">${esc(D.drawnRule ?? "A kind of connection is drawn only after a sample of it was read against the code and found right.")} Each closed box counts those that touch it or a box inside it.</div>`
    }${
      uncheckedRule()
        ? `
    <div class="gap" data-unchecked-rule>Drawn but not checked: ${esc(uncheckedRule())}</div>`
        : ""
    }
    ${heldGroups(mine)}
    ${nOthers ? `<h4>${nOthers.toLocaleString()} ${otherImageWords()}</h4><div class="src">They are not counted on the boxes.</div>${heldGroups(others)}` : ""}
    ${omittedEvidence()}
    ${quietKinds.length ? `<h4>Quiet lines</h4><p data-quiet-explanation>${esc(quietWords)}</p><p>${st.quiet ? "Quiet lines are enabled in the picture." : quietTotal ? `${countText(quietTotal, "quiet line")} hidden between the boxes shown here.` : "Quiet lines are hidden. None join the boxes shown here."} <button class="link" data-bar="quiet">${st.quiet ? "Hide quiet lines" : "Show quiet lines"}</button></p>` : ""}
    <h4>The grouping</h4>
    ${
      np.length
        ? `<div>${countText(omitted, "piece")} ${omitted === 1 ? "is" : "are"} left out of this grouping:</div>${panelList(
            np.map((x) => `<li>${x.pieces.toLocaleString()}: ${esc(x.why)}</li>`),
            "reason"
          )}`
        : ""
    }
    ${
      M.errors.length
        ? `<div class="warn">The grouping check found ${countText(M.errors.length, "fault")}:</div>${panelList(
            M.errors.map((e) => `<li>${esc(e)}</li>`),
            "fault"
          )}`
        : `<div class="src">Grouping check: every other piece is in exactly one group.</div>`
    }
    `;
  wireSourceLinks(bar);
  $("barx").onclick = () => toggleBar(false);
  for (const b of bar.querySelectorAll<HTMLButtonElement>("button[data-bar]"))
    b.onclick = toggleQuiet;
}
function keyedDisclosures(container: HTMLElement) {
  const occurrences = new Map<string, number>();
  return [...container.querySelectorAll("details")].map((detail) => {
    const path: unknown[] = [];
    for (
      let element: HTMLElement | null = detail;
      element && element !== container;
      element = element.parentElement
    ) {
      if (element.id) path.push(element.id);
      const data = Object.entries(element.dataset);
      if (data.length) path.push(data);
      else if (element instanceof HTMLDetailsElement)
        path.push(element.querySelector(":scope > summary")?.textContent);
    }
    const key = JSON.stringify(path);
    const index = occurrences.get(key) ?? 0;
    occurrences.set(key, index + 1);
    return [`${key}:${index}`, detail] as const;
  });
}
function disclosureState(container: HTMLElement) {
  return {
    open: new Map(keyedDisclosures(container).map(([key, detail]) => [key, detail.open])),
    scrollTop: container.scrollTop,
  };
}
function restoreDisclosures(container: HTMLElement, previous: ReturnType<typeof disclosureState>) {
  for (const [key, detail] of keyedDisclosures(container)) {
    const open = previous.open.get(key);
    if (open !== undefined) detail.open = open;
  }
  container.scrollTop = previous.scrollTop;
}
function keepDisclosures(container: HTMLElement) {
  const previous = disclosureState(container);
  return () => restoreDisclosures(container, previous);
}
function toggleQuiet() {
  const { view, room, sel, focus, focusLine } = st;
  const hasPair = () => lastPairs.some((pair) => pair.key === focus);
  const hadPair = hasPair();
  const bar = $("bar");
  const restoreBar = bar.hidden ? null : keepDisclosures(bar);
  st.quiet = !st.quiet;
  commit();
  void render().then(() => {
    const sameRoom = st.view === view && st.room === room;
    const samePanel =
      sameRoom &&
      st.sel === sel &&
      st.focus === focus &&
      st.focusLine === focusLine &&
      hasPair() === hadPair;
    const restorePanel = samePanel ? keepDisclosures($("panel")) : null;
    showPanel();
    restorePanel?.();
    if (sameRoom && !bar.hidden) restoreBar?.();
  });
}
function toggleBar(show?: boolean) {
  const bar = $("bar");
  bar.hidden = show === undefined ? !bar.hidden : !show;
  updateBar();
}
function nm(id: string) {
  const members = viewChildGroups.get(id);
  const title = members
    ? boxViews().groupName(members)
    : (viewGroups.get(id)?.name ?? boxViews().group(id)?.name);
  if (title) return title;
  return M.nodes[id]?.name ?? id;
}
function sourceLine(line: number | undefined): number | undefined {
  return line !== undefined && Number.isSafeInteger(line) && line > 0 ? line : undefined;
}

function repoLine(file: string, rawLine?: number): number | undefined {
  const line = sourceLine(rawLine);
  if (!D.repo || line === undefined) return line;
  const mapped = D.repo.lineMap?.[file];
  return mapped ? sourceLine(mapped[line]) : line;
}
function repoRange(file: string, range?: SourceExcerpt): [number, number] | undefined {
  if (!D.repo || !range) return undefined;
  const mapped = D.repo.lineMap?.[file];
  const useFileLines = D.repo.linkedSourceFiles?.includes(file) || !mapped;
  const from = sourceLine(useFileLines ? range[0] : mapped[range[0]]);
  const to = sourceLine(useFileLines ? range[1] : mapped[range[1]]);
  return from !== undefined && to !== undefined ? [from, to] : undefined;
}
function repoLink(file: string, line?: number, range?: SourceExcerpt) {
  if (!D.repo) return undefined;
  const mappedLine = repoLine(file, line);
  const span = mappedLine === undefined ? undefined : repoRange(file, range);
  return span && span[1] > span[0]
    ? githubSourceLink(D.repo.url, D.repo.commit, file, span[0], span[1])
    : githubSourceLink(D.repo.url, D.repo.commit, file, mappedLine);
}
function dateText(iso: string | null | undefined, compact = false) {
  if (!iso) return "";
  const d = new Date(iso);
  return isNaN(+d)
    ? iso
    : d.toLocaleDateString("en-GB", {
        day: "numeric",
        month: compact ? "short" : "long",
        year: compact ? undefined : "numeric",
        timeZone: "UTC",
      });
}
function groupHex(text: string): string {
  return text.replace(
    /\b0x([\da-f]{7,})\b/gi,
    (_, digits: string) => `0x${digits.replace(/([\da-f])(?=(?:[\da-f]{4})+$)/gi, "$1_")}`
  );
}
function citeHtml(c: Cite | string, ctx: string, verb = "") {
  if (c && typeof c === "object" && typeof c.file === "string" && c.file) {
    const line = sourceLine(c.line);
    const location = `${c.file}:${repoLine(c.file, line) ?? line ?? "?"}`;
    const text = c.symbol ? groupHex(c.symbol) : "";
    const preview = text === c.symbol ? short(text, 100) : text;
    const url = repoLink(c.file, line, D.codeExcerpts?.[c.file]?.[sourceExcerptKey(c)]);
    return `<button class="link" data-file="${esc(c.file)}" data-line="${line ?? 1}" data-excerpt="${esc(sourceExcerptKey(c))}" data-ctx="${esc(ctx)}">${verb ? `${esc(verb)} · ` : ""}${esc(location)}</button>${url ? ` <a href="${esc(url)}" target="_blank" rel="noopener" title="Open on GitHub at ${esc(D.repo?.short)}">GitHub</a>` : ""}${preview ? `<div class="src">${esc(preview)}</div>` : ""}`;
  }
  if (c && typeof c === "object")
    return `<span class="src">${esc(groupHex(c.name ?? c.pointer ?? ""))}</span>`;
  return `<span class="src">${esc(c)}</span>`;
}
function kindStatus(lines: FactLine[]) {
  const kinds = new Map<string, Kind>();
  for (const line of lines) {
    const checked = line.gates
      .map((key) => kindByKey.get(key))
      .filter((kind): kind is Kind => !!kind);
    for (const kind of checked.length ? checked : [kindOf(line)])
      if (kind.status) kinds.set(kind.key, kind);
  }
  return [...kinds.values()]
    .map((kind) => {
      const status =
        kind.openEndStatus && M.lines.some((line) => line.kind === kind.kind && hasOpenEnd(line))
          ? kind.openEndStatus
          : kind.status;
      const fields = kind.hiddenFields;
      const hidden = fields?.length
        ? `<div>${countText(fields.length, "field")} not shown:</div>${panelList(
            fields.map((reason) => `<li>${esc(reason)}</li>`),
            "field"
          )}`
        : "";
      return `<div class="src" data-kind-status>Checks · ${esc(D.checkNames?.[kind.key] ?? plainKind(kind))} · ${esc(status)}${hidden}</div>`;
    })
    .join("");
}
function viaText(v: unknown): string {
  if (!v) return "";
  if (typeof v === "string") return v;
  const o = v as any;
  return o.name ?? o.trait ?? o.interface ?? o.symbol ?? JSON.stringify(o);
}
function endList(x: unknown): Cite[] {
  if (Array.isArray(x)) return x as Cite[];
  if (x === null || x === undefined || x === "") return [];
  return [
    {
      name: x === "open" ? "open end: no single code line is cited for where it lands" : String(x),
    } as any,
  ];
}
function countText(n: number, one: string, many = `${one}s`) {
  return `${n.toLocaleString()} ${n === 1 ? one : many}`;
}
function panelDetails(summary: string, rows: string, attributes: string, open = false): string {
  return `<details ${attributes}${open ? " open" : ""}><summary>${summary}</summary>${rows}</details>`;
}
const panelListLimit = 10;

function foldRows(
  rows: string[],
  noun: string,
  renderFold: (rows: string[], summary: string) => string,
  active = -1,
  plural = `${noun}s`
) {
  if (rows.length <= panelListLimit) return rows.join("");
  const shown = rows.slice(0, panelListLimit);
  const folded = rows.slice(panelListLimit);
  if (active >= panelListLimit) {
    folded.splice(active - panelListLimit, 1);
    folded.unshift(shown.pop()!);
    shown.push(rows[active]);
  }
  return (
    shown.join("") +
    renderFold(
      folded,
      esc(
        `Show all ${folded.length.toLocaleString()} remaining ${folded.length === 1 ? noun : plural}`
      )
    )
  );
}

function panelList(rows: string[], noun: string, attributes = "", plural?: string) {
  const body = foldRows(
    rows,
    noun,
    (folded, summary) =>
      `<li class="list-fold">${panelDetails(summary, `<ul>${folded.join("")}</ul>`, "data-list-fold")}</li>`,
    -1,
    plural
  );
  return `<ul${attributes ? ` ${attributes}` : ""}>${body}</ul>`;
}

function panelRows(rows: string[], noun: string, active = -1, plural?: string, attributes = "") {
  if (!rows.length) return "";
  const body = foldRows(
    rows,
    noun,
    (folded, summary) => panelDetails(summary, `<div>${folded.join("")}</div>`, "data-list-fold"),
    active,
    plural
  );
  return `<div data-list-rows${attributes ? ` ${attributes}` : ""}>${body}</div>`;
}

function panelNames(heading: string, names: string[], noun: string) {
  return names.length <= panelListLimit
    ? `<p>${heading} · ${names.join(", ")}</p>`
    : `<p>${heading}</p>${panelList(
        names.map((name) => `<li>${name}</li>`),
        noun
      )}`;
}

function countKind(kind: string, n: number): string {
  const noun = D.countNouns?.[kind] ?? (D.callKinds?.includes(kind) ? "call" : undefined);
  return noun ? countText(n, noun) : `${countText(n, "connection")} · ${kindWords(kind)}`;
}

function childAtEnd(piece: string, box: string): string {
  const chain = ancestors(piece);
  const parent = chain.indexOf(box);
  return parent >= 0 ? (chain[parent + 1] ?? piece) : piece;
}
function endpointBreakdown(p: Pair, filter: string): string {
  const details: string[] = [];
  for (const b of bundlesOf(p)) {
    const kinds = new Map<string, Map<string, { from: string; to: string; count: number }>>();
    for (const l of b.lines) {
      if (filter && l.kind !== filter) continue;
      const swapped = b.undirected && !ancestors(l.from).includes(b.from);
      const from = childAtEnd(swapped ? l.to : l.from, b.from);
      const to = childAtEnd(swapped ? l.from : l.to, b.to);
      const pairs = kinds.get(l.kind) ?? new Map();
      const key = JSON.stringify([from, to]);
      const entry = pairs.get(key) ?? { from, to, count: 0 };
      entry.count++;
      pairs.set(key, entry);
      kinds.set(l.kind, pairs);
    }
    for (const [kind, pairs] of kinds) {
      if (pairs.size < 2) continue;
      const mark = b.undirected ? "—" : "→";
      const items = [...pairs.values()].sort(
        (a, z) => z.count - a.count || nm(a.from).localeCompare(nm(z.from))
      );
      const key = JSON.stringify([b.from, b.to, b.undirected, kind]);
      details.push(
        panelList(
          items.map(
            ({ from, to, count }) =>
              `<li>${esc(countKind(kind, count))} · ${linkedBox(from)} ${mark} ${linkedBox(to)}</li>`
          ),
          "pair",
          `data-endpoint-pairs="${esc(key)}"`
        )
      );
    }
  }
  return details.length
    ? `<section data-endpoint-breakdown><h3>Which parts this line joins</h3>${panelRows(details, "set of pairs", -1, "sets of pairs")}</section>`
    : "";
}

function linkedBox(id: string) {
  const name = esc(nm(id));
  return M.nodes[id] ? `<button class="link" data-reveal="${esc(id)}">${name}</button>` : name;
}

function frameSize(bytes: number) {
  if (bytes % (1024 * 1024) === 0) return `${bytes / (1024 * 1024)} MiB`;
  if (bytes % 1024 === 0) return `${bytes / 1024} KiB`;
  return countText(bytes, "byte");
}

function frameSummary(lines: FactLine[]) {
  const bySize = new Map<number, FrameCount[]>();
  for (const line of lines)
    for (const frames of line.frameCounts ?? []) {
      const sameSize = bySize.get(frames.bytes) ?? [];
      sameSize.push(frames);
      bySize.set(frames.bytes, sameSize);
    }
  return [...bySize]
    .map(([bytes, entries]) => {
      const size = frameSize(bytes);
      const complete = entries.every((entry) => entry.ids);
      let count = 0;
      if (complete) {
        const spans = entries
          .map((entry) => entry.ids!)
          .sort((a, b) => a.prefix.localeCompare(b.prefix) || a.start - b.start);
        let prior: (typeof spans)[number] | undefined;
        for (const span of spans) {
          const start =
            prior?.prefix === span.prefix ? Math.max(span.start, prior.end + 1) : span.start;
          count += Math.max(0, span.end - start + 1);
          if (!prior || prior.prefix !== span.prefix || span.end > prior.end) prior = span;
        }
      } else count = entries.reduce((total, entry) => total + entry.count, 0);
      const noun = lines.length > 1 && !complete ? "frame mapping" : "frame";
      return `${count.toLocaleString()} × ${size} ${count === 1 ? noun : `${noun}s`}`;
    })
    .join(" · ");
}

function isFault(l: FactLine) {
  return D.faultKinds?.includes(l.kind) ?? false;
}
function isStop(l: FactLine) {
  return D.faultStopKinds?.includes(l.kind) ?? false;
}
function faultProgram(id: string) {
  const programs = programByPiece();
  return programs.get(id) ?? id;
}
function faultFact(l: FactLine) {
  return D.faultFacts?.find(
    (fact) => fact.fault_rows.includes(l.id) || (isStop(l) && fact.part === l.from)
  );
}
function partName(id: string) {
  return M.nodes[id]?.name ?? D.nodes.find((node) => node.id === id)?.name ?? id;
}
const joinNames = (names: string[]) => new Intl.ListFormat("en").format(names);
function threadCount(program: string) {
  return D.nodes.filter((node) => node.parent === program && D.threadKinds?.includes(node.kind))
    .length;
}
function citedFaultOutcome(fact: FaultFact, hasBoxNote = false) {
  const part = partName(fact.part);
  const handler = fact.handler ? partName(fact.handler) : null;
  const n = threadCount(fact.part);
  const subject = n > 1 ? `If any ${part} thread faults` : `If ${part} faults`;
  const sentences: string[] = [];
  if (handler && fact.suspends?.length) {
    const parts = fact.suspends.map((id) =>
      id === fact.part && n > 1 ? `${part} (all ${countText(n, "thread")})` : partName(id)
    );
    sentences.push(`${subject}, the ${handler} suspends ${joinNames(parts)}.`);
  } else if (handler && fact.suspends?.length === 0 && !hasBoxNote) {
    sentences.push(`${subject}, the ${handler} suspends no other program.`);
  }
  if (!hasBoxNote && fact.faulter_resumed === false && !fact.suspends?.includes(fact.part))
    sentences.push(`${part} stays blocked after a fault.`);
  if (handler && fact.not_suspended?.length) {
    const who = hasBoxNote ? `${subject}, the ${handler}` : `The ${handler}`;
    sentences.push(`${who} does not suspend ${joinNames(fact.not_suspended.map(partName))}.`);
    sentences.push("The sources do not establish whether those programs keep running.");
  } else if (fact.not_suspended == null)
    sentences.push("The sources do not say what keeps running.");
  if (fact.suspends == null)
    sentences.unshift(
      handler
        ? `${subject}, its fault goes to ${handler}. The sources do not say what stops.`
        : `${subject}, the sources do not say what stops.`
    );
  return sentences.join(" ");
}
function faultOutcome(line: FactLine, where: "from" | "to" | "line") {
  const fact = faultFact(line);
  if (fact) return citedFaultOutcome(fact);
  const program = faultProgram(line.from);
  const rules = isStop(line)
    ? [line]
    : M.lines.filter((row) => isStop(row) && row.from === program);
  const text = rules.map((row) => D.faultWords?.[row.id]?.[where] ?? row.name).filter(Boolean);
  const unknown = text.length
    ? "The rows do not say what keeps running."
    : "The rows do not say what stops or what keeps running.";
  return [...new Set([...text, unknown])].join(" ");
}
function faultEvidence(fact: FaultFact | undefined) {
  if (!fact) return "";
  const bySource = new Map(
    Object.values(fact.cites ?? {})
      .flat()
      .map((cite) => [JSON.stringify(cite), cite])
  );
  const missing = fact.not_found ?? [];
  if (!bySource.size && !missing.length) return "";
  const target = `fault${rowSeq++}`;
  const rows = [
    ...[...bySource.values()].map((cite) => `<li>${citeHtml(cite, target)}</li>`),
    ...missing.map(({ what, why }) => `<li>${esc(what)} · ${esc(why)}</li>`),
  ];
  return `<details><summary>Fault rule sources</summary>${panelList(rows, "source")}<div id="${target}"></div></details>`;
}

let rowSeq = 0;
function signalHtml(line: FactLine, target: string): string {
  const { from, to, signalSenders = [] } = line;
  if (!signalSenders.length) return "";
  const capabilities =
    signalSenders.length > 1
      ? `${nm(from)} and ${nm(to)} can signal each other on this channel.`
      : `${nm(signalSenders[0])} can signal ${nm(signalSenders[0] === from ? to : from)} on this channel.`;
  const note = D.signalNotes?.[line.id];
  return `<p>${esc(capabilities)}</p>${
    note
      ? `<p>${esc(note.text)}</p><details><summary>Notification sources</summary>${panelList(
          note.sources.map((cite) => `<li>${citeHtml(cite, target)}</li>`),
          "source"
        )}</details>`
      : ""
  }`;
}
interface LineCitation {
  cite: Cite;
  side: "from" | "to";
}

function xmlInteger(
  symbol: string | undefined,
  attr: "page_size" | "size" | "vaddr" | "phys_addr"
) {
  const value = new RegExp(`\\b${attr}="(0x[\\da-f]+|\\d+)"`, "i").exec(symbol ?? "")?.[1];
  return value ? BigInt(value) : undefined;
}

function frameEvidence(
  line: FactLine,
  citations: LineCitation[],
  render: (row: LineCitation) => string
) {
  const frames = new Map<string, LineCitation[]>();
  const declarations: LineCitation[] = [];
  const other: LineCitation[] = [];
  for (const row of citations) {
    const { cite } = row;
    const name = cite.pointer && /(?:^|:\s+Frame\s+)(frame_\S+)(?=\s|$)/.exec(cite.name ?? "")?.[1];
    if (name) {
      const evidence = frames.get(name) ?? [];
      evidence.push(row);
      frames.set(name, evidence);
    } else if (cite.file && /^<(?:map|memory_region)\s/.test(cite.symbol ?? ""))
      declarations.push(row);
    else other.push(row);
  }
  if (!frames.size)
    return {
      html: panelList(
        citations.map((row) => `<li>${render(row)}</li>`),
        "source"
      ),
      hasFrames: false,
    };

  const backing = line.sharedRegion
    ? (M.checkedLines ?? M.lines).find(
        (mapping) =>
          mapping.from === line.from &&
          mapping.to === line.sharedRegion &&
          D.frameKinds?.includes(mapping.kind) &&
          mapping.frameCounts?.length
      )
    : undefined;
  const region =
    declarations.find((row) => row.cite.symbol?.startsWith("<memory_region "))?.cite.symbol ??
    (line.sharedRegion
      ? (M.nodes[line.sharedRegion] ?? D.nodes.find((node) => node.id === line.sharedRegion))?.code
          ?.symbol
      : undefined);
  const defaultBytes = xmlInteger(region, "page_size");
  const counts = line.frameCounts ?? backing?.frameCounts ?? [];
  const singleCount =
    counts.length === 1 && counts[0].count === frames.size ? counts[0] : undefined;
  const groups = new Map<number | undefined, string[]>();
  for (const name of frames.keys()) {
    const matches = counts.filter(({ ids }) => {
      if (!ids || !name.startsWith(ids.prefix)) return false;
      const suffix = name.slice(ids.prefix.length);
      return /^\d+$/.test(suffix) && Number(suffix) >= ids.start && Number(suffix) <= ids.end;
    });
    const sizes = new Set(matches.map((count) => count.bytes));
    const bytes =
      sizes.size === 1
        ? matches[0].bytes
        : (singleCount?.bytes ??
          (!counts.length && defaultBytes ? Number(defaultBytes) : undefined));
    const group = groups.get(bytes) ?? [];
    group.push(name);
    groups.set(bytes, group);
  }

  const run = [...frames.keys()].map((name) => /^(.*?)(\d+)$/.exec(name));
  const contiguous = run.every(
    (match, index) => match && match[1] === run[0]?.[1] && Number(match[2]) === index
  );
  const knownBytes = [...groups.keys()].every((bytes) => bytes !== undefined);
  const totalBytes = knownBytes
    ? [...groups].reduce((sum, [bytes, names]) => sum + BigInt(bytes!) * BigInt(names.length), 0n)
    : undefined;
  const wholeRegion =
    contiguous && totalBytes !== undefined && totalBytes === xmlInteger(region, "size");
  const ranges = wholeRegion
    ? declarations
        .filter(({ cite }) => cite.symbol?.startsWith("<map "))
        .flatMap(({ side, cite }) => {
          const base = xmlInteger(cite.symbol, "vaddr");
          const slots = [...frames.values()].map((evidence) =>
            evidence.find(
              (row) => row.side === side && row.cite.pointer?.includes("/PageTable/slots/")
            )
          );
          const first = /\bslot (\d+): Frame /.exec(slots[0]?.cite.name ?? "");
          const slotRun =
            first &&
            slots.every((row, index) => {
              const slot = /\bslot (\d+): Frame /.exec(row?.cite.name ?? "");
              return slot && Number(slot[1]) === Number(first[1]) + index;
            });
          return base === undefined || !slotRun
            ? []
            : [
                {
                  label: line.sharedRegion
                    ? `${nm(side === "from" ? line.from : line.to)} virtual`
                    : "virtual",
                  base,
                },
              ];
        })
    : [];
  const physical = xmlInteger(region, "phys_addr");
  if (wholeRegion && physical !== undefined)
    ranges.push({ label: "build physical", base: physical });
  const address = (value: bigint) => groupHex(`0x${value.toString(16)}`);
  const sizeByName = new Map(
    [...groups].flatMap(([bytes, names]) => names.map((name) => [name, bytes] as const))
  );
  let offset = 0n;
  const offsets = new Map<string, bigint>();
  if (ranges.length)
    for (const name of frames.keys()) {
      offsets.set(name, offset);
      offset += BigInt(sizeByName.get(name)!);
    }
  const entries = [...groups].map(([bytes, names]) => {
    const limits = ranges.map(({ label, base }) => {
      const first = address(base + offsets.get(names[0])!);
      const last = address(base + offsets.get(names[names.length - 1])!);
      return `${label} ${first}${first === last ? "" : ` to ${last}`}`;
    });
    const label = [
      countText(names.length, "frame"),
      bytes ? `${frameSize(bytes)} each` : "",
      ...limits,
    ]
      .filter(Boolean)
      .join(" · ");
    const rows = names
      .map(
        (name) =>
          `<li data-frame-name="${esc(name)}">${frames
            .get(name)!
            .map((row) => `<div>${render(row)}</div>`)
            .join("")}</li>`
      )
      .join("");
    return panelDetails(`Show all ${esc(label)}`, `<ul>${rows}</ul>`, "data-frame-group");
  });
  const named = panelList(
    declarations.map((row) => `<li>${render(row)}</li>`),
    "declaration"
  );
  return {
    html:
      named +
      panelRows(entries, "frame size group") +
      (other.length
        ? panelList(
            other.map((row) => `<li>${render(row)}</li>`),
            "source"
          )
        : ""),
    hasFrames: true,
  };
}

function connectionRows(lines: FactLine[], mapping = false) {
  return panelRows(
    lines.map((line) => rowHtml(line, mapping ? frameSummary([line]) : "")),
    "connection",
    lines.findIndex((line) => line.id === st.focusLine)
  );
}

function rowHtml(l: FactLine, frames = "") {
  const k = kindOf(l);
  const id = `r${rowSeq++}`;
  const via = viaText(l.via);
  const call = D.callKinds?.includes(l.kind);
  const sites = call ? endList(l.ends.from).filter((cite) => cite.file && cite.line).length : 0;
  const citations: LineCitation[] = [
    ...endList(l.ends.from).map((cite) => ({ cite, side: "from" }) as const),
    ...endList(l.ends.to).map((cite) => ({ cite, side: "to" }) as const),
  ];
  const endNote = (side: "from" | "to") =>
    l.endNotes?.[side]
      ? `<div class="src" data-end-note="${side}">${esc(l.endNotes[side]!)} (words that an agent wrote, not generated)</div>`
      : "";
  const lastOf = (side: "from" | "to") => citations.filter((row) => row.side === side).at(-1);
  const citeItem = (row: LineCitation) =>
    (call && row.side === "from" && row.cite.file && row.cite.line
      ? citeHtml(row.cite, id, "Show this call")
      : `${row.side} ${citeHtml(row.cite, id)}`) +
    (l.endNotes && row === lastOf(row.side) ? endNote(row.side) : "");
  const outsideItem = (side: "from" | "to") =>
    l.outsideEnds?.includes(side)
      ? [
          `<li>${side} ${esc(nm(side === "from" ? l.from : l.to))} (outside this repository: no code to show)</li>`,
        ]
      : [];
  const evidence = l.outsideEnds?.length
    ? {
        html: panelList(
          [
            ...outsideItem("from"),
            ...citations.map((row) => `<li>${citeItem(row)}</li>`),
            ...outsideItem("to"),
          ],
          "source"
        ),
        hasFrames: false,
      }
    : frameEvidence(l, citations, citeItem);
  const alone = (["from", "to"] as const).filter((side) => l.endNotes?.[side] && !lastOf(side));
  if (alone.length)
    evidence.html += alone
      .map(
        (side) => `<div>${side} ${esc(nm(side === "from" ? l.from : l.to))}: ${endNote(side)}</div>`
      )
      .join("");
  const crossings = Array.isArray(l.crosses)
    ? l.crosses.map((c) =>
        esc(groupHex(typeof c === "string" ? c : `${c.what ?? ""}${c.type ? ` (${c.type})` : ""}`))
      )
    : [];
  const resolvedNames = l.kind === "app/uses-module" && crossings.length > 0;
  const crossEvidence =
    crossings.length > panelListLimit
      ? panelList(
          crossings.map((crossing) => `<li>${crossing}</li>`),
          "crossing"
        )
      : crossings.join("; ");
  return `<div class="member ${l.id === st.focusLine ? "on" : ""}" data-line="${esc(l.id)}">
    ${l.name && (l.words || l.written) ? `<div><b>${esc(l.name)}</b></div>` : ""}${l.words && l.name ? `<div class="src">${esc(l.words)}</div>` : ""}
    <b>${esc(nm(l.from))}</b> ${esc(intoClosure(l) && D.closureWords?.say ? D.closureWords.say.one : say(k, 1))} <b>${esc(nm(l.to))}</b>${via ? ` <span class="k">through ${esc(via)}</span>` : ""}${
      l.sinceCheck
        ? `
    <div class="gap" data-since-check="${esc(l.sinceCheck)}">${esc(rowSinceSentence(l))}</div>`
        : ""
    }
    ${sites > 1 ? `<p>${countText(1, "call pair")} · ${countText(sites, "call site")}</p>` : ""}
    ${signalHtml(l, id)}
    <div><button class="link" data-follow="${esc(l.id)}">Show these two pieces</button></div>
    ${evidence.html}
    <div id="${id}"></div>
    ${[l.from, l.to]
      .map(
        (x) => Object.entries(D.rowNotes ?? {}).find(([p]) => x === p || x.startsWith(`${p}/`))?.[1]
      )
      .filter(Boolean)
      .slice(0, 1)
      .map((w) => `<div class="src">${esc(w!)}</div>`)
      .join("")}
    ${!hasHead(l) ? `<div class="gap">${D.undirectedKinds?.includes(l.kind) || k.arrow === "none" ? `No arrowhead: direction not drawn.${D.directionNotes?.[l.kind] ? ` ${esc(D.directionNotes[l.kind])}` : ""}` : "No arrowhead: which way this goes is not checked."}</div>` : ""}
    ${isFault(l) || isStop(l) ? `<p>${esc(faultOutcome(l, "line"))}</p>${faultEvidence(faultFact(l))}` : ""}
    ${l.open ? `<div class="src">${esc(l.open)}</div>` : ""}
    ${frames && !evidence.hasFrames ? `<div>${esc(frames)}</div>` : ""}
    ${resolvedNames ? `<details><summary>Resolved Rust names (${crossings.length})</summary><div class="src">${crossEvidence}</div></details>` : crossings.length ? `${frames ? '<details><summary class="src">Frame mappings in the source</summary>' : ""}<div class="src">crosses: ${crossEvidence}</div>${frames ? "</details>" : ""}` : ""}
    ${l.resolvedBy ? `<details><summary class="src">how the generator found it</summary><div class="src">${esc(l.resolvedBy)}</div></details>` : ""}
  </div>`;
}
function sharedRegionRows(lines: FactLine[]): string {
  const regions = new Map<string, FactLine[]>();
  for (const line of lines) {
    if (!line.sharedRegion) continue;
    const rows = regions.get(line.sharedRegion) ?? [];
    rows.push(line);
    regions.set(line.sharedRegion, rows);
  }
  const groups = [...regions];
  const list = groups.map(([region, rows]) => {
    const programEnds = new Set(rows.flatMap(({ from, to }) => [from, to]));
    const mappings = (M.checkedLines ?? M.lines).filter(
      (line) =>
        line.to === region && programEnds.has(line.from) && D.frameKinds?.includes(line.kind)
    );
    const frames = frameSummary(rows.some((row) => row.frameCounts?.length) ? rows : mappings);
    const name =
      M.nodes[region]?.name ?? D.nodes.find((node) => node.id === region)?.name ?? region;
    const focused = rows.some((row) => row.id === st.focusLine);
    return panelDetails(
      `${esc(name)}${frames ? ` · ${esc(frames)}` : ""}${uncheckedHtml(rows)}`,
      connectionRows(rows),
      `class="member${focused ? " on" : ""}" data-shared-region="${esc(region)}"`,
      focused
    );
  });
  return panelRows(
    list,
    "region",
    groups.findIndex(([, rows]) => rows.some((row) => row.id === st.focusLine)),
    undefined,
    `data-more-regions="${esc(lines[0].kind)}"`
  );
}

function directionHtml(b: Bundle, filter: string) {
  const to = M.nodes[b.to];
  const visible = filter ? b.lines.filter((line) => line.kind === filter) : b.lines;
  if (!visible.length) return "";
  const nTxt = countText(visible.length, "connection");
  const scope = JSON.stringify([b.from, b.to, b.undirected]);
  let html = `<div class="dir" data-bundle="${esc(scope)}"><h3>${b.undirected ? `Between ${esc(nm(b.from))} and ${esc(nm(b.to))}, direction not drawn: ${nTxt}` : `${esc(nm(b.from))} → ${esc(nm(b.to))}: ${nTxt}`}</h3>`;
  if (b.agent && to?.usedFor)
    html += `<p class="agent">“${esc(to.usedFor)}” <span class="src">(words that an agent wrote, not generated)</span></p>`;
  const byKind = new Map<string, FactLine[]>();
  for (const l of visible) {
    const rows = byKind.get(l.kind) ?? [];
    rows.push(l);
    byKind.set(l.kind, rows);
  }
  const kindRows = [...byKind.values()].sort((a, c) => a.length - c.length);
  const sections = kindRows.map((ls) => {
    const k = kindOf(ls[0]);
    const ordinary = ls.filter((l) => !l.sharedRegion);
    const groups = new Map<string, { heading: string; lines: FactLine[] }>();
    const facts = new Map(D.nodes.map((node) => [node.id, node]));
    for (const line of ordinary) {
      const fault = isFault(line);
      const calls = D.callKinds?.includes(line.kind);
      const box = fault ? faultProgram(line.from) : calls ? partnerGroup(line.to, facts) : null;
      const group = groupOf(line);
      const key = box ?? group.key;
      const entry = groups.get(key) ?? { heading: box ? nm(box) : group.words, lines: [] };
      entry.lines.push(line);
      groups.set(key, entry);
    }
    const ordered = [...groups].sort(
      (a, c) => c[1].lines.length - a[1].lines.length || a[1].heading.localeCompare(c[1].heading)
    );
    const checkBody = `${kindStatus(ls)}${k.note ? `<div class="src">${esc(k.note)}</div>` : ""}`;
    const checksFold = checkBody
      ? `<details class="panel-checks"><summary>How these connections were checked</summary>${checkBody}</details>`
      : "";
    const title = `<div><b>${esc(sayAlone(k, ls.length))}</b> <span class="src">${countText(ls.length, "connection")} of this kind on this line</span>${uncheckedHtml(ls)}</div>${checksFold}`;
    const note = "";
    const entries = ordered.map(([key, { heading, lines }]) => {
      const mapping = D.frameKinds?.includes(k.kind);
      const frames = mapping ? frameSummary(lines) : "";
      const body = connectionRows(lines, mapping);
      if (ordinary.length === 1 && !isFault(lines[0])) return body;
      const count = D.callKinds?.includes(k.kind)
        ? countText(lines.length, "call pair")
        : countKind(k.kind, lines.length);
      const summary = `${esc(heading)} · ${frames ? `${esc(frames)} across ` : ""}${esc(count)}${uncheckedHtml(lines)}`;
      const attr = isFault(lines[0]) ? ` data-fault-route-group="${esc(key)}"` : "";
      const group = panelDetails(
        summary,
        body,
        `class="member" data-line-group="${esc(key)}"${attr}`,
        lines.some((line) => line.id === st.focusLine)
      );
      return isFault(lines[0])
        ? `<div>${group}<p>${esc(faultOutcome(lines[0], "line"))}</p></div>`
        : group;
    });
    return `<section>${title}${note}${sharedRegionRows(ls)}${panelRows(
      entries,
      "group",
      ordered.findIndex(([, { lines }]) => lines.some((line) => line.id === st.focusLine))
    )}</section>`;
  });
  html += panelRows(
    sections,
    "kind",
    kindRows.findIndex((lines) => lines.some((line) => line.id === st.focusLine))
  );
  return html + "</div>";
}
function showPanel(showSource: boolean | void = false, previous?: ViewPanelState) {
  syncRoomPanel();
  if (comparison?.showHistoricalBox(st.focus ? null : st.sel)) return;
  const P = $("panel");
  if (previous) pairFilter = { ...previous.filter };
  try {
    showPanelInner(!!showSource);
    if (selectionForm && !st.focus && st.sel && M.nodes[st.sel]?.children.length) {
      const id = st.sel;
      const open = document.createElement("button");
      open.className = "link";
      open.textContent = "Open this box";
      open.onclick = () => {
        const room = openingRoom(id);
        void goToRoom(room, room, false, viewLocation());
      };
      P.querySelector("h2")?.after(open);
    }
    if (selectionGroups.length && st.sel && !st.focus) {
      const section = document.createElement("section");
      const title = document.createElement("h3");
      title.textContent = "Connections by group";
      const groups = selectionGroups.map((pair) => {
        const other = pair.a === st.sel ? pair.b : pair.a;
        const name = other === st.room ? "Parts inside this view" : nm(other);
        return `<li><button class="link" data-selection-group="${esc(pair.key)}">${esc(name)} · ${countText(pairCount(pair), "connection")}</button></li>`;
      });
      section.innerHTML = panelList(groups, "group");
      section.prepend(title);
      for (const button of section.querySelectorAll<HTMLButtonElement>(
        "button[data-selection-group]"
      )) {
        button.onclick = () => focusSelectionGroup(button.dataset.selectionGroup!);
      }
      P.querySelector("h2")?.after(section);
    }
  } catch (err) {
    console.error(err);
    P.innerHTML = `<h2>This panel could not be shown</h2><p class="gap">${esc(String(err))}</p><p class="src">The picture is unchanged. Press Esc to clear the selection.</p>`;
  }
  updatePhonePanelTitle();
  const key = `${st.focus}|${st.sel}`;
  if (key !== lastPanelKey) {
    lastPanelKey = key;
    if (!P.querySelector(".member.on")) P.scrollTop = 0;
  }
  lastPanelHash = frame.hash;
  if (previous) restoreDisclosures(P, previous.disclosures);
}
let lastPanelKey = "",
  lastPanelHash = "";
function showPanelInner(showSource: boolean) {
  if (st.focus) {
    const p =
      lastPairs.find((x) => x.key === st.focus) ?? omittedPairs.find((x) => x.key === st.focus);
    if (p) return showPair(p);
  }
  if (st.focusLine) {
    const row = M.lines.find((line) => line.id === st.focusLine);
    if (row) {
      const { text: label, agent } = bundleLabel([row], row.to);
      const undirected = !hasHead(row),
        a = [row.from, row.to].sort()[0],
        b = a === row.from ? row.to : row.from;
      const bundle = { from: row.from, to: row.to, lines: [row], label, agent, undirected };
      return showPair({
        key: pairKey(a, b),
        a,
        b,
        ab: !undirected && a === row.from ? bundle : null,
        ba: !undirected && a !== row.from ? bundle : null,
        un: undirected ? bundle : null,
      });
    }
  }
  if (st.sel && M.nodes[st.sel]) return showNode(st.sel, showSource);
  const groupId = st.sel && membersOf(st.sel) ? st.sel : boxViews().group(st.room) ? st.room : null;
  if (groupId) {
    const members = membersOf(groupId)!;
    const held = D.held.filter((row) =>
      [row.from, row.to].some(
        (end) =>
          M.nodes[end] &&
          (groupId === st.room
            ? ancestors(end).some((piece) => members.includes(piece))
            : rep(end) === groupId)
      )
    );
    $("panel").innerHTML = `<h2>${esc(nm(groupId))}</h2>${heldList(held, groupId)}${panelList(
      members.map((id) => `<li>${linkedBox(id)}</li>`),
      "box",
      undefined,
      "boxes"
    )}`;
    return wirePanel();
  }
  if (st.room !== entryRoom() && st.room !== ROOT && M.nodes[st.room]) return showNode(st.room);
  showHint();
}
function holdsText(): string {
  const nouns = new Map<string, number>();
  for (const line of M.lines) {
    const noun = D.countNouns?.[line.kind] ?? "connection";
    nouns.set(noun, (nouns.get(noun) ?? 0) + 1);
  }
  const parts = [...nouns].map(([noun, n]) => countText(n, noun));
  return parts.length < 2 ? parts.join("") : `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}`;
}
function showHint() {
  const nL = M.lines.length;
  const waiting = D.kinds.some((kind) => kind.rows > 0) && !D.kinds.some((kind) => kind.passed);
  const empty = waiting
    ? "No connections are drawn because no kind has passed its checks yet."
    : "This grouping shows no connections.";
  const sc = computeStackCounts(stackCtx());
  const topQuick =
    sc.primaryPartId !== ROOT
      ? `<div class="panel-actions"><button type="button" class="panel-btn" id="panel-open-top">Open Top view →</button><button type="button" class="panel-btn panel-btn--quiet" id="panel-open-primary">Open ${esc(sc.primaryPartName)} →</button></div>`
      : `<div class="panel-actions"><button type="button" class="panel-btn" id="panel-open-top">Open Top view →</button></div>`;
  $("panel").innerHTML =
    `<div class="panel-eyebrow">${st.stack ? "3D STACK OVERVIEW" : "LEVEL 01 · SYSTEM"}</div>
    <h2 class="system-title">${esc(D.system)}</h2>
    ${nL && D.systemSummary ? `<p class="agent">${esc(D.systemSummary)} <span class="src">(words that an agent wrote)</span></p>` : ""}
    <div class="panel-stats">
      <div class="panel-stat"><b>${sc.parts}</b><span>Parts</span></div>
      <div class="panel-stat"><b>${sc.pieces}</b><span>Pieces</span></div>
      <div class="panel-stat"><b>${sc.leaves}</b><span>${esc(M.levels[2]?.toLowerCase().includes("package") ? "Packages" : "Items")}</span></div>
    </div>
    ${st.stack ? topQuick : ""}
    <p class="src">${nL ? `${D.holdsByNoun ? esc(holdsText()) : countText(nL, "connection")}. ${heldCounts()}` : empty}</p>
    <p class="hint">${st.stack ? "Click any slab or block on the 3D stack to turn it flat." : "Click a box to select & light its path; click again or press Enter to open it."}</p>
    <details class="panel-section"><summary>Keyboard shortcuts</summary><p class="src">/ finds a box. Click selects; Enter or double-click opens. Esc clears selection or steps back up. Alt+← / Alt+→ navigate history.</p></details>
    <details class="panel-section"><summary>About this picture</summary>${statusHtml().replace(/^<h3>.*?<\/h3>/, "")}</details>`;
  const btnTop = document.getElementById("panel-open-top");
  if (btnTop) btnTop.onclick = () => stackCallbacks().onOpenRoom(ROOT, null);
  const btnPrimary = document.getElementById("panel-open-primary");
  if (btnPrimary) btnPrimary.onclick = () => stackCallbacks().onOpenRoom(sc.primaryPartId, null);
  wirePanel();
}
function statusHtml() {
  const r = D.repo;
  const div = curDiv() as any;
  const name = div.division.replace(/^\S+\s+/, "");
  const notes = D.about ?? [];
  const callsDrawn = D.kinds.some((kind) => kind.passed && (D.callKinds ?? []).includes(kind.kind));
  const insideCalls = callsDrawn ? D.insideCalls : 0;
  const unresolved = Object.values(M.nodes).some((node) => node.unresolved > 0);
  const whose = loaded.has(st.view)
    ? "comes from the grouping file you opened"
    : edited.size
      ? "was proposed by an agent, and you changed it in this page"
      : "was proposed by an agent";
  const missing = D.knownMissing.length;
  const missingText =
    missing === 1
      ? ", and a connection we know is missing"
      : missing > 1
        ? `, and ${countText(missing, "connection")} we know are missing`
        : "";
  return `<h3>About this picture</h3>
    ${r ? `<p class="src">The code links open main ${esc(r.short)} on GitHub.</p>` : D.commit ? `<p class="src">Commit ${esc(D.commit.slice(0, 12))}.</p>` : ""}
    ${panelRows(
      notes.map((s) => `<p class="src">${esc(s)}</p>`),
      "note"
    )}${
      uncheckedRule()
        ? `
    <p class="gap" data-unchecked-rule>${esc(uncheckedRule())}</p>`
        : ""
    }
    <p class="src">The grouping “${esc(name)}” ${whose}. It is a judgement, not a fact: change it with “Edit grouping” and save it as a file. Changing it never adds or removes a connection.</p>
    <p class="src">“What is not shown” lists the ${esc(heldNoun())} rows this picture does not draw, the quiet lines${missingText}. Counted elsewhere: ${insideCalls ? `the ${esc(countText(insideCalls, "call"))} inside modules, above; ` : ""}the lines inside a closed box, counted on that box until you open it${unresolved ? "; calls the generator could not resolve, on the box that holds them." : "."}${D.setAsideExample ? ` The generator also set some finds aside with a reason, such as ${esc(D.setAsideExample)}; they are in the facts file, not on this page.` : ""}</p>`;
}
let pairFilter = { key: "", kind: "" };
function quietSplitText(rows: FactLine[], quietRows: FactLine[]): string {
  const counts = new Map<string, number>();
  for (const line of rows)
    if (!quietInView(line)) counts.set(line.kind, (counts.get(line.kind) ?? 0) + 1);
  const others = [...counts].map(([kind, n]) => {
    const noun = D.countNouns?.[kind];
    if (noun) return countText(n, noun);
    const k = D.kinds.find((x) => x.kind === kind);
    return k?.line
      ? n === 1
        ? k.line.one.replace(/^an? /, "1 ")
        : k.line.many.replace("{n}", n.toLocaleString())
      : countText(n, "connection");
  });
  const quietNames = [
    ...new Set(quietRows.map((line) => D.quietNames?.[line.kind] ?? plainKind(kindOf(line)))),
  ];
  const quiet = quietRows.length,
    other = rows.length - quiet;
  const list = (names: string[]) =>
    names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names.at(-1)}`;
  return (
    `With quiet lines on, ${quiet.toLocaleString()} of them ${quiet === 1 ? "is a quiet line" : "are quiet lines"}: ${list(quietNames)}. ` +
    `The other ${other.toLocaleString()} ${other === 1 ? "is" : "are"} what the line carries with quiet lines off: ${list(others)}.`
  );
}
function showPair(p: Pair) {
  rowSeq = 0;
  const [x, y] = !p.un && !p.ab && p.ba ? [p.b, p.a] : [p.a, p.b];
  const mark = p.un ? "—" : p.ab && p.ba ? "⇄" : "→";
  const kinds = new Map(
    bundlesOf(p).flatMap((b) => b.lines.map((line) => [line.kind, kindWords(line.kind)] as const))
  );
  const key = `${st.view}|${p.key}|${st.focusLine ?? ""}`;
  if (key !== pairFilter.key || !kinds.has(pairFilter.kind)) pairFilter = { key, kind: "" };
  const words = pairWordsFor(p);
  const rows = bundlesOf(p).flatMap((b) => b.lines);
  const quietRows = st.quiet ? rows.filter(quietInView) : [];
  const quietSplit =
    quietRows.length && quietRows.length < rows.length
      ? ` <span data-quiet-split>${esc(quietSplitText(rows, quietRows))}</span>`
      : "";
  const missingLink =
    words?.missingLink && (D.knownMissing.length || D.heldConnectionNotes?.length)
      ? ` <button class="link" id="pair-known-missing" aria-controls="bar">${esc(words.missingLink)}</button>`
      : "";
  let html = `<div class="panel-eyebrow">CONNECTION · ${countText(pairCount(p), "ROW").toUpperCase()}</div>
    <h2>${esc(nm(x))} ${mark} ${esc(nm(y))}</h2>
    <div class="k">${countText(pairCount(p), "connection")} on this line${quietSplit ? ` · ${quietSplit}` : ""}</div>${uncheckedLineHtml(p, rows)}
    ${words ? (D.pairWordsByAgent ? `<p class="agent">“${esc(pairLabel(p) ?? "")}”: ${esc(words.panel)} <span class="src">(words that an agent wrote)</span>${missingLink}</p>` : `<p>${esc(words.panel)}${missingLink}</p>`) : ""}${D.frameEndNote && st.room && (p.a === st.room || p.b === st.room) ? `<p class="frame-end-note">${esc(D.frameEndNote.replaceAll("{part}", nm(st.room)))}</p>` : ""}
    <div ${kinds.size <= 1 ? "hidden" : ""}><label for="panel-kind" class="src">Filter by kind</label> <select id="panel-kind"><option value="">All kinds</option>${[
      ...kinds,
    ]
      .sort((a, b) => a[1].localeCompare(b[1]))
      .map(
        ([kind, words]) =>
          `<option value="${esc(kind)}"${pairFilter.kind === kind ? " selected" : ""}>${esc(words)}</option>`
      )
      .join("")}</select></div>`;
  if (words?.evidence?.length && D.repo) {
    html += `<details><summary>Source for this label</summary>${panelList(
      words.evidence.map((cite) => `<li>${citeHtml(cite, "pair-words-code")}</li>`),
      "source"
    )}<div id="pair-words-code"></div></details>`;
  }
  html += endpointBreakdown(p, pairFilter.kind);
  const rules: string[] = [];
  for (const b of bundlesOf(p)) {
    html += directionHtml(
      { ...b, lines: b.lines.filter((line) => !isStop(line)) },
      pairFilter.kind
    );
    const effects = directionHtml({ ...b, lines: b.lines.filter(isStop) }, pairFilter.kind);
    if (effects) rules.push(effects);
  }
  if (rules.length)
    html += `<section data-monitor-rules><h3>Monitor fault rules</h3><p>These rules say which programs the monitor suspends after a fault.</p>${rules.join("")}</section>`;
  $("panel").innerHTML = html;
  if (missingLink)
    $("pair-known-missing").onclick = () => {
      toggleBar(true);
      const heading = $("known-missing");
      const notes = heading.nextElementSibling;
      if (notes instanceof HTMLDetailsElement) notes.open = true;
      heading.focus({ preventScroll: true });
      heading.scrollIntoView({ block: "start" });
    };
  const filter = $("panel-kind") as HTMLSelectElement;
  filter.onchange = () => {
    pairFilter.kind = filter.value;
    showPair(p);
    $("panel-kind").focus();
  };
  wirePanel();
  $("panel").querySelector(".member.on")?.scrollIntoView({ block: "center" });
}
interface Partner {
  n: number;
  kinds: Map<string, number>;
  calls: number;
  inside: Map<string, Map<string, number>>;
}
function partners(id: string, corePinsListed = false) {
  const out = new Map<string, Partner>();
  const inn = new Map<string, Partner>();
  const both = new Map<string, Partner>();
  for (const l of M.lines) {
    if (corePinsListed && D.corePinKinds?.includes(l.kind) && ancestors(l.to).includes(id))
      continue;
    const fi = ancestors(l.from).includes(id),
      ti = ancestors(l.to).includes(id);
    if (fi === ti) continue;
    const other = fi ? l.to : l.from;
    const m = !hasHead(l) ? both : fi ? out : inn;
    const e = m.get(other) ?? {
      n: 0,
      kinds: new Map(),
      calls: 0,
      inside: new Map<string, Map<string, number>>(),
    };
    const here = childAtEnd(fi ? l.from : l.to, id);
    if (here !== id && !M.nodes[id]?.division) {
      const counts = e.inside.get(here) ?? new Map<string, number>();
      counts.set(l.kind, (counts.get(l.kind) ?? 0) + 1);
      e.inside.set(here, counts);
    }
    e.n++;
    e.kinds.set(l.kind, (e.kinds.get(l.kind) ?? 0) + 1);
    if (D.callKinds?.includes(l.kind)) e.calls++;
    m.set(other, e);
  }
  return { out, inn, both };
}

function partnerGroup(id: string, facts: Map<string, FactNode>): string {
  const seen = new Set<string>();
  for (let node = facts.get(id); node && !seen.has(node.id); node = facts.get(node.parent ?? "")) {
    if (D.partnerGroupKinds?.includes(node.kind)) return node.id;
    seen.add(node.id);
  }
  return (
    ancestors(id)
      .slice(1, -1)
      .reverse()
      .find((box) => M.nodes[box]?.division) ?? id
  );
}
function partnerList(
  parts: Map<string, Partner>,
  title: string,
  direction: "in" | "out" | "both",
  facts: Map<string, FactNode>
): string {
  if (!parts.size) return "";
  const groups = new Map<
    string,
    { n: number; kinds: Map<string, number>; parts: [string, Partner][] }
  >();
  let n = 0,
    calls = 0,
    callers = 0;
  const totals = new Map<string, number>();
  for (const [id, value] of parts) {
    n += value.n;
    calls += value.calls;
    if (value.calls) callers++;
    const owner = partnerGroup(id, facts);
    const group = groups.get(owner) ?? {
      n: 0,
      kinds: new Map<string, number>(),
      parts: [] as [string, Partner][],
    };
    group.n += value.n;
    group.parts.push([id, value]);
    for (const [kind, count] of value.kinds) {
      group.kinds.set(kind, (group.kinds.get(kind) ?? 0) + count);
      totals.set(kind, (totals.get(kind) ?? 0) + count);
    }
    groups.set(owner, group);
  }
  const counts = (kinds: Map<string, number>) =>
    [...kinds].map(([kind, count]) => esc(countKind(kind, count))).join(", ");
  const partRow = (id: string, value: Partner) => {
    const inside = [...value.inside].map(
      ([piece, kinds]) => `${esc(nm(piece))} (${counts(kinds)})`
    );
    const parts =
      inside.length > panelListLimit
        ? `<div class="src">Inside: ${panelList(
            inside.map((part) => `<li>${part}</li>`),
            "part"
          )}</div>`
        : inside.length
          ? ` <span class="src">· inside: ${inside.join(", ")}</span>`
          : "";
    return `<li>${linkedBox(id)} · ${counts(value.kinds)}${parts}</li>`;
  };
  const names = [...groups]
    .sort((a, b) => b[1].n - a[1].n || nm(a[0]).localeCompare(nm(b[0])))
    .map(([owner, group]) => {
      const total = counts(group.kinds);
      if (group.parts.length === 1 && group.parts[0][0] === owner)
        return partRow(owner, group.parts[0][1]);
      const children = group.parts
        .sort((a, b) => b[1].n - a[1].n || nm(a[0]).localeCompare(nm(b[0])))
        .map(([child, value]) => partRow(child, value));
      return `<li>${panelDetails(`${esc(nm(owner))} · ${total}`, panelList(children, "part"), `data-partner-group="${esc(owner)}"`)}</li>`;
    });
  const transfer = [...totals]
    .filter(([kind]) => !D.callKinds?.includes(kind))
    .map(([kind, count]) => {
      const words = D.partnerCountWords?.[kind];
      return words ? countText(count, words[0], words[1]) : countKind(kind, count);
    });
  const callSummary = calls
    ? `${countText(calls, "call pair")}${direction === "in" ? ` from ${countText(callers, "part")}` : ""}`
    : "";
  const summary = [callSummary, ...transfer].filter(Boolean).join(" · ");
  return `<h3>${title} (${n.toLocaleString()})</h3><p data-connection-counts="${direction}">${esc(summary)}</p>${panelList(names, "part", `id="connections-${direction}"`)}`;
}

function programMemberships(includeBuildLinks = false) {
  const factsById = new Map(D.nodes.map((node) => [node.id, node]));
  const direct = new Map<string, Set<string>>();
  const add = (piece: string, program: string) => {
    const programs = direct.get(piece) ?? new Set<string>();
    programs.add(program);
    direct.set(piece, programs);
  };
  for (const [program, members] of Object.entries(D.programMembers ?? {})) {
    for (const piece of members) add(piece, program);
  }
  for (const node of D.nodes) {
    if (!direct.has(node.id) && D.programKinds?.includes(node.kind)) add(node.id, node.id);
  }
  if (includeBuildLinks && D.programLinkKind) {
    for (const line of M.checkedLines ?? M.lines) {
      const program = factsById.get(line.to);
      if (line.kind === D.programLinkKind && program && D.programKinds?.includes(program.kind))
        add(line.from, program.id);
    }
  }
  const map = new Map<string, Set<string>>();
  for (const id of Object.keys(M.nodes)) {
    const seen = new Set<string>();
    for (
      let node = factsById.get(id);
      node && !seen.has(node.id);
      node = factsById.get(node.parent ?? "")
    ) {
      seen.add(node.id);
      const members = direct.get(node.id);
      if (members) {
        map.set(id, members);
        break;
      }
    }
  }
  return map;
}

const ownership = new WeakMap<ViewModel, Map<string, string>>();
function programByPiece() {
  let available = ownership.get(M);
  if (!available) {
    available = new Map(
      [...programMemberships()].map(([piece, programs]) => [piece, [...programs].at(-1)!])
    );
    ownership.set(M, available);
  }
  return available;
}

const splits = new WeakMap<ViewModel, Map<string, Set<string>>>();
function splitPrograms(id: string) {
  let byBox = splits.get(M);
  if (!byBox) {
    byBox = new Map();
    const whole = new Map<string, Set<string>>();
    const boxes = new Map<string, Set<string>>();
    for (const [piece, programs] of programMemberships(true)) {
      const chain = ancestors(piece);
      for (const program of programs) {
        if (programs.size === 1) {
          const all = whole.get(program);
          whole.set(program, new Set(all ? chain.filter((box) => all.has(box)) : chain));
        }
        const some = boxes.get(program) ?? new Set<string>();
        for (const box of chain) some.add(box);
        boxes.set(program, some);
      }
    }
    for (const [program, some] of boxes) {
      const all = whole.get(program);
      if (!all) continue;
      for (const box of some) {
        if (all.has(box) || (box !== program && !M.nodes[box].division)) continue;
        const programs = byBox.get(box) ?? new Set<string>();
        programs.add(program);
        byBox.set(box, programs);
      }
    }
    splits.set(M, byBox);
  }
  return byBox.get(id) ?? [];
}

type RequestStatus = "drawn" | "held" | "other";
interface OutsideHost {
  id: string;
  name: string;
  purpose?: string;
  drawn: number;
  held: number;
  other: number;
}
const hostsByView = new WeakMap<ViewModel, Map<string, Map<string, OutsideHost>>>();
function outsideHosts(id: string): OutsideHost[] {
  if (!D.outsideRequestKinds?.length) return [];
  let byBox = hostsByView.get(M);
  if (!byBox) {
    const boxes = new Map<string, Map<string, OutsideHost>>();
    function add(row: { kind: string; from: string; to: string }, status: RequestStatus) {
      const host = M.nodes[row.to];
      if (
        !host ||
        !D.outsideKinds?.includes(host.kind) ||
        !D.outsideRequestKinds?.includes(row.kind)
      )
        return;
      const words = D.outsideHostWords?.[host.id];
      const from = new Set(ancestors(row.from));
      for (const box of ancestors(host.id).slice(1)) {
        if (from.has(box)) continue;
        const list = boxes.get(box) ?? new Map<string, OutsideHost>();
        const item = list.get(host.id) ?? {
          id: host.id,
          name: words?.name ?? host.name,
          purpose: words?.purpose,
          drawn: 0,
          held: 0,
          other: 0,
        };
        item[status]++;
        list.set(host.id, item);
        boxes.set(box, list);
      }
    }
    for (const line of M.lines) add(line, "drawn");
    for (const line of D.held) add(line, line.other ? "other" : "held");
    byBox = boxes;
    hostsByView.set(M, byBox);
  }
  return [...(byBox.get(id)?.values() ?? [])].sort((a, b) => a.name.localeCompare(b.name));
}
function outsideBoxBadges(id: string): string[] {
  const hosts = outsideHosts(id);
  const box = M.nodes[id];
  if (
    !hosts.length ||
    !box?.division ||
    !allOutside(id) ||
    (box.parent && box.parent !== ROOT && allOutside(box.parent))
  )
    return [];
  const drawn = hosts.filter((host) => host.drawn);
  const uses = Object.entries(D.outsideBoxUses ?? {})
    .filter(([, ids]) => drawn.some((host) => ids.includes(host.id)))
    .map(([purpose]) => purpose)
    .join(", ");
  const held = hosts.filter((host) => host.held && D.outsideHostWords?.[host.id]?.showWhenHeld);
  const summary = [
    drawn.length ? countText(drawn.length, "host") : "",
    uses,
    ...held.map((host) => `${host.purpose ?? host.name} held`),
  ]
    .filter(Boolean)
    .join(" · ");
  const notes = held.flatMap((host) => D.outsideHostWords?.[host.id]?.heldNote ?? []);
  return [...(summary ? [summary] : []), ...notes];
}
function outsidePanel(id: string): string {
  const hosts = outsideHosts(id);
  if (!hosts.length) return "";
  const list = (status: RequestStatus, heading: string) => {
    const items = hosts.filter((host) => host[status]);
    return items.length
      ? `<h4>${heading}</h4>${panelList(
          items.map(
            (host) =>
              `<li data-host-${status}><b>${esc(host.name)}</b> · ${countText(host[status], "request")}${host.purpose ? ` · ${esc(host.purpose)}` : ""}</li>`
          ),
          "destination"
        )}`
      : "";
  };
  return `<section id="outside-hosts"><h3>Request destinations</h3>${list("drawn", "Requests shown")}${list("held", "Requests held back")}${list("other", "Requests on other images")}</section>`;
}

drawingHooks.boxBadges = (id) => {
  const badges = outsideBoxBadges(id);
  if (normalRoomRows()) return badges;
  const programs = [...splitPrograms(id)].map(partName).sort((a, b) => a.localeCompare(b));
  if (programs.length === 1) badges.unshift(`holds only part of program ${programs[0]}`);
  if (programs.length > 1) badges.unshift(`holds parts of programs ${joinNames(programs)}`);
  return badges;
};

function ruleOnOwnBoxes(line: FactLine): boolean {
  const a = ancestors(line.from),
    b = ancestors(line.to);
  const shared = a.filter((id, index) => b[index] === id).length;
  return (
    [
      [a[shared], line.from],
      [b[shared], line.to],
    ] as const
  ).every(([box, end]) => !!box && ![...splitPrograms(box)].includes(faultProgram(end)));
}
function faultPanel(id: string, shownNotes: Set<string>) {
  const inside = (piece: string) => ancestors(piece).includes(id);
  const incoming = M.lines.filter((line) => isFault(line) && inside(line.to) && !inside(line.from));
  const routes = new Map<string, FactLine[]>();
  for (const line of incoming) {
    const key = pairKey(faultProgram(line.from), line.to);
    const rows = routes.get(key) ?? [];
    rows.push(line);
    routes.set(key, rows);
  }
  const received = [...routes.values()].map(
    (lines) =>
      `<li>${linkedBox(faultProgram(lines[0].from))} · ${countText(lines.length, "fault route")} to ${linkedBox(lines[0].to)}. ${esc(faultOutcome(lines[0], "line"))}${faultEvidence(faultFact(lines[0]))}</li>`
  );
  const rules = M.lines.filter((line) => isStop(line) && inside(line.from) !== inside(line.to));
  const programsWithRules = new Set(rules.map((line) => line.from));
  const outgoing = (D.faultFacts ?? []).filter(
    (fact) =>
      inside(fact.part) &&
      !programsWithRules.has(fact.part) &&
      (!fact.handler || !inside(fact.handler))
  );
  const own = (D.faultFacts ?? []).filter(
    (fact) => fact.part === id && !outgoing.includes(fact) && !programsWithRules.has(fact.part)
  );
  const section = (part: string, text: string, evidence: string) => {
    const heading =
      threadCount(part) > 1
        ? `If any ${partName(part)} thread faults`
        : `If ${partName(part)} faults`;
    const rest = text.startsWith(`${heading}, `) ? text.slice(heading.length + 2) : text;
    const body = rest.charAt(0).toUpperCase() + rest.slice(1);
    return `<section data-fault-rule><h4>${esc(heading)}</h4><p>${esc(body)}</p>${evidence}</section>`;
  };
  const outcomes = [...outgoing, ...own].map((fact) =>
    section(fact.part, citedFaultOutcome(fact, shownNotes.has(fact.part)), faultEvidence(fact))
  );
  const monitorRules = rules.map((line) =>
    section(
      line.from,
      faultOutcome(line, inside(line.from) ? "from" : "to"),
      `${ruleOnOwnBoxes(line) ? `<p><button class="link" data-follow="${esc(line.id)}">Show the monitor rule on the picture</button></p>` : ""}${faultEvidence(faultFact(line))}`
    )
  );
  return (
    (received.length ? `<h3>Faults received</h3>${panelList(received, "fault route")}` : "") +
    panelRows([...outcomes, ...monitorRules], "fault rule")
  );
}

function coreGroups(id: string): string {
  const pins = M.lines.filter(
    (line) => D.corePinKinds?.includes(line.kind) && ancestors(line.to).includes(id)
  );
  if (pins.length < 2 || !M.nodes[id]?.children.length) return "";
  const byCore = new Map<string, FactLine[]>();
  for (const pin of pins) {
    const rows = byCore.get(pin.to) ?? [];
    rows.push(pin);
    byCore.set(pin.to, rows);
  }
  if (!M.nodes[id].children.every((child) => byCore.has(child))) return "";
  const groups = [...byCore]
    .sort((a, b) => nm(a[0]).localeCompare(nm(b[0]), undefined, { numeric: true }))
    .map(([core, lines]) => {
      const names = lines.map((line) => nm(line.from)).sort((a, b) => a.localeCompare(b));
      const caption = `${esc(nm(core))} · ${countText(lines.length, "piece")} pinned${names.length <= panelListLimit ? ` · ${names.map(esc).join(", ")}` : ""}`;
      return `<li>${panelDetails(caption, connectionRows(lines), `data-core-group="${esc(core)}"`)}</li>`;
    });
  return `<h3>${countText(byCore.size, "processor core")} · ${countText(pins.length, "pin")}</h3>${panelList(groups, "processor core")}`;
}

function groupNameFromAgent(v: ViewNode) {
  const names = D.agentNames?.[v.id];
  return v.division && v.nameBy !== "person" && Array.isArray(names) && names.includes(v.name);
}
function heldList(rows: typeof D.held, id: string): string {
  const counted = rows.filter((row) => !row.other),
    other = rows.filter((row) => row.other);
  let html = "";
  if (counted.length) {
    const cin = outsideIn(id),
      cout = outsideIn(id, "out");
    const separate = other.length
      ? `; ${other.length.toLocaleString()} ${otherImageWords(true)}`
      : "";
    const directions =
      cin === null
        ? ":"
        : `: ${cin.toLocaleString()} come in, ${(cout ?? 0).toLocaleString()} go out${separate}.`;
    html += `<p class="gap">${counted.length.toLocaleString()} more ${esc(heldNoun())}, not shown${directions}</p>${heldGroups(counted, id)}`;
  }
  if (other.length)
    html += `<p class="gap">${other.length.toLocaleString()} ${otherImageWords()}, so the box does not count them:</p>${heldGroups(other, id)}`;
  return html;
}
function showNode(id: string, showSource = false) {
  const v = M.nodes[id];
  const sourceFirst = showSource || (id === st.room && !v.division);
  rowSeq = 0;
  const lvl = M.levels[ancestors(id).length - 2];
  const changed = edited.has(`${st.view}|${id}`),
    fromFile = loaded.has(st.view);
  const generatedName = groupNameFromAgent(v);
  const by = changed
    ? "words that you or an agent wrote"
    : fromFile
      ? "words from the grouping file you opened"
      : "words that an agent wrote";
  const description = v.division
    ? `${lvl ? `Level “${esc(lvl)}” · ` : ""}${countText(v.children.length, "box", "boxes")} inside`
    : `Generated from the code · ${esc(D.nodeWords?.[v.kind] ?? v.kind)}`;
  const depthIdx = Math.max(0, ancestors(id).length - 1);
  const levelEyebrow = `LEVEL 0${Math.min(4, depthIdx)} · ${esc((lvl ?? (v.division ? "PART" : (D.nodeWords?.[v.kind] ?? v.kind))).toUpperCase())}`;
  const openBtn =
    v.children.length && id !== st.room
      ? `<div class="panel-actions"><button type="button" class="panel-btn" id="panel-open-node">Open ${esc(v.name)} →</button></div>`
      : "";
  let html = `<div class="panel-eyebrow">${levelEyebrow}</div><h2${generatedName ? ' class="agent"' : ""}>${esc(v.name)}${generatedName ? ' <span class="src">(name from an agent)</span>' : ""}</h2><div class="k">${description}</div>${openBtn}`;
  const ownLine = boxLine(id);
  if (ownLine) html += `<p class="box-line">${esc(ownLine)}</p>`;
  if (!v.division && D.nodeNotes?.[id])
    html += `<p class="agent">${esc(D.nodeNotes[id])} <span class="src">(words that an agent wrote)</span></p>`;
  const codeSection = v.code
    ? `<h3>Code</h3>${citeHtml(v.code as Cite, "nodecode")}<div id="nodecode"></div>`
    : "";
  if (sourceFirst) html += codeSection;
  const claim = claimText(v);
  if (claim) html += `<p class="gap">${esc(claim)}</p>`;
  if (v.usedFor)
    html += `<p class="agent">What others use it for: “${esc(v.usedFor)}” <span class="src">(${by})</span></p>`;
  if (v.note) html += `<p class="agent">${esc(v.note)} <span class="src">(${by})</span></p>`;
  const sharedPrograms = normalRoomRows()
    ? [...splitPrograms(id)].map(partName).sort((a, b) => a.localeCompare(b))
    : [];
  if (sharedPrograms.length)
    html += `<p class="src">Holds part of ${esc(joinNames(sharedPrograms))}.</p>`;
  if (id === st.room && normalRoomRows() && !st.quiet && viewQuietOutside.size) {
    html += panelNames(
      "Neighbors on quiet lines",
      [...viewQuietOutside]
        .sort()
        .map(
          (other) =>
            `${linkedBox(other)} · ${countText(quietLines.get(other)?.count ?? 0, "quiet line")}`
        ),
      "box"
    );
  }
  if (id === st.room && v.division && v.children.length) {
    html += `<details class="panel-section" open><summary>Boxes inside · ${v.children.length}</summary>${panelList(
      v.children.map((child) => `<li>${linkedBox(child)}</li>`),
      "box",
      undefined,
      "boxes"
    )}</details>`;
  }
  const internal = insideCount.get(id) ?? 0;
  const hidden = st.quiet ? 0 : (quietLines.get(id)?.count ?? 0);
  const heldRows = D.held.filter((row) =>
    [row.from, row.to].some((end) => M.nodes[end] && ancestors(end).includes(id))
  );
  const held = heldRows.filter((row) => !row.other).length;
  if (internal || hidden || held)
    html += `<div class="src" data-box-counts>${internal ? `<p>${countText(internal, "connection")} inside this box. Open the box to see its parts and their lines.</p>` : ""}${hidden ? `<p>${countText(hidden, "quiet line")} hidden to keep the picture readable. Use Show quiet lines to draw them.</p>` : ""}${held ? `<p>${countText(held, "connection")} held back by checks or because a check is still due.</p>` : ""}</div>`;
  const programs = Object.values(M.nodes).filter(
    (piece) => D.programKinds?.includes(piece.kind) && ancestors(piece.id).includes(id)
  );
  if (v.division && programs.length) {
    const kinds = new Map<string, ViewNode[]>();
    for (const program of programs) {
      const list = kinds.get(program.kind) ?? [];
      list.push(program);
      kinds.set(program.kind, list);
    }
    for (const [kind, list] of kinds) {
      const noun = D.nodeWords?.[kind] ?? kind;
      html += panelNames(
        `${esc(countText(list.length, noun))} in this group`,
        list.map(({ id }) => linkedBox(id)),
        noun
      );
    }
  }
  for (const program of programs) {
    const threads = [...programByPiece()].filter(
      ([piece, owner]) => owner === program.id && D.threadKinds?.includes(M.nodes[piece].kind)
    );
    if (threads.length)
      html += panelNames(
        `${countText(threads.length, "thread")} of ${linkedBox(program.id)}`,
        threads.map(([piece]) => linkedBox(piece)),
        "thread"
      );
  }
  const shownNotes = new Set<string>();
  const notes = [];
  for (const [piece, words] of Object.entries(D.boxNotes ?? {})) {
    if (!M.nodes[piece] || !ancestors(piece).includes(id)) continue;
    const text =
      id === piece
        ? words.self
        : programs.every((program) => program.id === faultProgram(piece))
          ? words.holder
          : undefined;
    if (!text) continue;
    notes.push(`<p>${esc(text)}</p>`);
    shownNotes.add(piece);
  }
  html += panelRows(notes, "note");
  const cores = coreGroups(id);
  html += cores;
  html += faultPanel(id, shownNotes);
  html += outsidePanel(id);
  if (v.unresolved)
    html += `<p class="gap">${v.unresolved === 1 ? "1 call inside it is not resolved by the generator, so it is not drawn." : `${esc(v.unresolved)} calls inside it are not resolved by the generator, so they are not drawn.`}</p>`;
  html += heldList(heldRows, id);
  if (!sourceFirst) html += codeSection;
  const { out, inn, both } = partners(id, !!cores);
  const facts = new Map(D.nodes.map((node) => [node.id, node]));
  const outCount = [...out.values()].reduce((s, e) => s + e.n, 0);
  const inCount = [...inn.values()].reduce((s, e) => s + e.n, 0);
  const bothCount = [...both.values()].reduce((s, e) => s + e.n, 0);
  if (v.children.length || outCount || inCount) {
    html += `<div class="panel-stats">
      <div class="panel-stat"><b>${v.children.length}</b><span>Inside</span></div>
      <div class="panel-stat"><b>${outCount}</b><span>Out</span></div>
      <div class="panel-stat"><b>${inCount}</b><span>In</span></div>
    </div>`;
  }
  const outHtml = partnerList(out, "Connections out, by part", "out", facts);
  const inHtml = partnerList(inn, "Connections in, by part", "in", facts);
  const bothHtml = partnerList(
    both,
    "Connections with direction not drawn, by part",
    "both",
    facts
  );
  if (outHtml)
    html += `<details class="panel-section"><summary>Connections out · ${outCount}</summary>${outHtml.replace(/^<h3>.*?<\/h3>/, "")}</details>`;
  if (inHtml)
    html += `<details class="panel-section"><summary>Connections in · ${inCount}</summary>${inHtml.replace(/^<h3>.*?<\/h3>/, "")}</details>`;
  if (bothHtml)
    html += `<details class="panel-section"><summary>Undirected · ${bothCount}</summary>${bothHtml.replace(/^<h3>.*?<\/h3>/, "")}</details>`;
  if (st.edit) html += editHtml(v);
  $("panel").innerHTML = html;
  const openNodeBtn = document.getElementById("panel-open-node");
  if (openNodeBtn) openNodeBtn.onclick = () => void goToRoom(openingRoom(id), null);
  wirePanel();
  if (v.code && sourceFirst && $("panel-toggle").getAttribute("aria-expanded") === "true")
    void showCode(
      v.code.file,
      sourceLine(v.code.line) ?? 1,
      "nodecode",
      sourceExcerptKey(v.code),
      showSource,
      sourceFirst
    );
}
async function showCode(
  file: string,
  line: number,
  target: string,
  key: string,
  scrollToLine = true,
  sourceFirst = false
) {
  const box = document.getElementById(target);
  if (!box) return;
  box.innerHTML = `<div class="src">reading the code…</div>`;
  let source: string | undefined;
  try {
    const sources = await files();
    source = Object.hasOwn(sources, file) ? sources[file] : undefined;
  } catch (error) {
    if (box.isConnected)
      box.textContent = error instanceof Error ? error.message : "Could not load the source files.";
    return;
  }
  if (!box.isConnected) return;
  if (source === undefined) {
    box.innerHTML = `<p class="gap">This file is not in the page.</p>`;
    return;
  }
  const all = source.split(/\r?\n/);
  const aligned = D.repo?.linkedSourceFiles?.includes(file);
  const mapped = D.repo?.lineMap?.[file];
  const focus = (aligned ? sourceLine(mapped?.[line]) : undefined) ?? line;
  if (all[focus - 1] === undefined) {
    box.innerHTML = `<p class="gap">The cited line is not in this file.</p>`;
    return;
  }
  const bounds = D.codeExcerpts?.[file]?.[key];
  const [from, to, firstColumn, lastColumn] = bounds ?? [focus, focus];
  const checkoutOnly = !aligned && mapped && mapped[line] === undefined;
  const note = checkoutOnly ? `<div class="src">Checkout line ${esc(line)}</div>` : "";
  const unavailable = bounds ? "" : `<div class="src">Statement bounds unavailable.</div>`;
  const number = (row: number) =>
    !aligned && mapped && !checkoutOnly ? (sourceLine(mapped[row]) ?? "") : row;
  const shift = focus - line;
  const context = (D.codeNotes ?? [])
    .filter((item) => item.file === file && to - shift >= item.from && from - shift <= item.to)
    .map((item, i) => {
      const ctx = `${target}-note-${i}`;
      return `<div class="src" data-source-note><p>${esc(item.text)}</p>${panelList(
        item.sources.map((cite) => `<li>${citeHtml(cite, ctx)}</li>`),
        "source"
      )}<div id="${esc(ctx)}"></div></div>`;
    })
    .join("");
  const excerpt = `<pre class="code">${all
    .slice(from - 1, to)
    .map((text, i) => {
      const row = from + i;
      const excerptLine = text.slice(
        row === from ? firstColumn : undefined,
        row === to ? lastColumn : undefined
      );
      return `<span class="${row === focus ? "hit" : ""}"><i>${esc(number(row))}</i><code>${esc(excerptLine)}</code></span>`;
    })
    .join("")}</pre>`;
  box.innerHTML = note + unavailable + (sourceFirst ? excerpt + context : context + excerpt);
  wireSourceLinks(box);
  if (scrollToLine) box.querySelector(".hit")?.scrollIntoView({ block: "nearest" });
}
function wireSourceLinks(parent: HTMLElement) {
  for (const b of parent.querySelectorAll<HTMLButtonElement>("button[data-file]"))
    b.onclick = () => {
      const line = Number(b.dataset.line);
      return void showCode(b.dataset.file!, line, b.dataset.ctx!, b.dataset.excerpt ?? `${line}:`);
    };
}
function wirePanel() {
  const P = $("panel");
  wireSourceLinks(P);
  for (const b of P.querySelectorAll<HTMLButtonElement>("button[data-follow]"))
    b.onclick = () => void follow(b.dataset.follow!, viewLocation());
  for (const b of P.querySelectorAll<HTMLButtonElement>("button[data-reveal]"))
    b.onclick = () => void reveal(b.dataset.reveal!, false, false, viewLocation());
  wireEdit(P);
}
async function follow(lineId: string, from: ViewLocation | null = null) {
  const row = M.lines.find((line) => line.id === lineId);
  if (!row) return;
  const a = ancestors(row.from),
    b = ancestors(row.to);
  st.room = a.filter((id, index) => b[index] === id).at(-1) ?? ROOT;
  st.focusLine = row.id;
  st.sel = null;
  visibleTree();
  st.focus = pairKey(rep(row.from), rep(row.to));
  commit(from, row.id);
  await render();
  showPanel();
  revealFocused();
}
function revealFocused() {
  if (!st.focus) return;
  const canvas = $("canvas"),
    svg = $("svg");
  const boxes = st.focus
    .split("⇄")
    .map((id) => `g.node[data-id="${CSS.escape(id)}"] > rect.box`)
    .join(",");
  const ends = () => [...svg.querySelectorAll(boxes)].map((box) => box.getBoundingClientRect());
  if (!ends().length) return;
  const margin = 12;
  const shift = (low: number, high: number, start: number, end: number) =>
    high > end - margin
      ? Math.min(high - end + margin, low - start - margin)
      : low < start + margin
        ? low - start - margin
        : 0;
  const view = canvas.getBoundingClientRect(),
    first = ends();
  canvas.scrollTop += shift(
    Math.min(...first.map((r) => r.top)),
    Math.max(...first.map((r) => r.bottom)),
    view.top,
    view.bottom
  );
  canvas.scrollLeft += shift(
    Math.min(...first.map((r) => r.left)),
    Math.max(...first.map((r) => r.right)),
    view.left,
    view.right
  );
  syncPinnedFrame();
  const pin = $("pinned-frame");
  const pinned = pin.hidden ? 0 : (pin.querySelector("svg")?.getBoundingClientRect().height ?? 0);
  const covered =
    pinned + margin - (Math.min(...ends().map((r) => r.top)) - canvas.getBoundingClientRect().top);
  if (pinned && covered > 0) {
    canvas.scrollTop -= covered;
    syncPinnedFrame();
  }
}
async function reveal(
  id: string,
  open = false,
  showSource = false,
  from: ViewLocation | null = null
) {
  if (!M.nodes[id] && !boxViews().group(id)) return;
  const target = boxViews().group(id);
  const room = target || (open && M.nodes[id]?.children.length) ? id : boxViews().containing(id);
  await goToRoom(room, id, showSource, from);
}
function centerOn(id: string) {
  void reveal(id);
}

function curDiv(): Division {
  return D.divisions[st.view];
}
function editHtml(v: ViewNode) {
  if (!v.division)
    return `<h3>Change the grouping</h3><div class="src">Drag this box onto a dashed box to move it there.</div>`;
  const p = curDiv().parts.find((x) => x.id === v.id)!;
  return `<h3>Change the grouping</h3>
    <label class="src">Name</label><input class="name" data-edit="name" value="${esc(p.name)}">
    <label class="src">What others use it for (shown on lines into it)</label><input class="name" data-edit="used_for" value="${esc(p.used_for ?? "")}">
    <label class="src">Your note</label><input class="name" data-edit="note" value="${esc(p.note ?? "")}">
    <div style="margin-top:6px"><button data-edit-act="add">Add a group inside</button> <button data-edit-act="del">Remove this group (its contents go up one level)</button></div>
    <div class="src">Drag a box onto a dashed box to move it. Save with “Save grouping” at the top.</div>`;
}
function wireEdit(P: HTMLElement) {
  for (const inp of P.querySelectorAll<HTMLInputElement>("input[data-edit]"))
    inp.onchange = () => {
      const p = curDiv().parts.find((x) => x.id === st.sel);
      if (!p) return;
      const k = inp.dataset.edit as "name" | "used_for" | "note";
      edited.add(`${st.view}|${p.id}`);
      (p as any)[k] = inp.value || undefined;
      if (k === "name" && inp.value) {
        p.name = inp.value;
        p.name_by = "person";
      }
      rebuild();
    };
  for (const b of P.querySelectorAll<HTMLButtonElement>("button[data-edit-act]"))
    b.onclick = () => {
      const div = curDiv();
      const p = div.parts.find((x) => x.id === st.sel);
      if (!p) return;
      const from = b.dataset.editAct === "add" ? viewLocation() : null;
      if (from) {
        let i = 1;
        while (div.parts.some((x) => x.id === `${p.id}-new${i}`)) i++;
        div.parts.push({
          id: `${p.id}-new${i}`,
          name: "New group",
          name_by: "person",
          in: p.id,
          pieces: [],
        });
        edited.add(`${st.view}|${p.id}-new${i}`);
        edited.add(`${st.view}|${p.id}`);
        st.room = p.id;
      } else {
        edited.add(`${st.view}|${p.in}`);
        for (const c of div.parts) if (c.in === p.id) c.in = p.in;
        const parent = div.parts.find((x) => x.id === p.in);
        if (parent) parent.pieces.push(...p.pieces);
        else div.not_placed.push({ pieces: p.pieces, why: `its group “${p.name}” was removed` });
        div.parts.splice(div.parts.indexOf(p), 1);
        if (st.room === p.id) st.room = p.in ?? ROOT;
        st.sel = p.in;
      }
      rebuild(from);
    };
}
const edited = new Set<string>();
let editSnap: { divs: Division[]; edited: Set<string> } | null = null;
const loaded = new Set<number>();
let dragMoved = false;
function startDrag(ev: MouseEvent, id: string) {
  ev.stopPropagation();
  dragMoved = false;
  const x0 = ev.clientX,
    y0 = ev.clientY;
  let over: string | null = null;
  const move = (e: MouseEvent) => {
    if (Math.abs(e.clientX - x0) + Math.abs(e.clientY - y0) > 6) dragMoved = true;
    if (!dragMoved) return;
    for (const node of document.querySelectorAll(".node.drop")) node.classList.remove("drop");
    const t = (document.elementFromPoint(e.clientX, e.clientY) as Element | null)?.closest(
      ".node.part"
    ) as SVGGElement | null;
    const target = t?.dataset.id;
    over =
      target && M.nodes[target]?.division && target !== id && !ancestors(target).includes(id)
        ? target
        : null;
    if (over) t!.classList.add("drop");
  };
  const up = () => {
    window.removeEventListener("mousemove", move);
    window.removeEventListener("mouseup", up);
    for (const node of document.querySelectorAll(".node.drop")) node.classList.remove("drop");
    if (dragMoved && over) moveInto(id, over);
    setTimeout(() => (dragMoved = false), 0);
  };
  window.addEventListener("mousemove", move);
  window.addEventListener("mouseup", up);
}
function moveInto(id: string, target: string) {
  if (comparison && comparison.picture !== "wanted") return;
  const div = curDiv();
  const part = div.parts.find((x) => x.id === id);
  edited.add(`${st.view}|${target}`);
  if (part) {
    part.in = target;
    edited.add(`${st.view}|${id}`);
  }
  if (!part) {
    for (const p of div.parts) p.pieces = p.pieces.filter((x) => x !== id);
    div.parts.find((x) => x.id === target)!.pieces.push(id);
  }
  st.room = target;
  st.sel = id;
  toast(`Moved “${nm(id)}” into “${nm(target)}”`);
  rebuild();
}
function rebuild(from: ViewLocation | null = null) {
  renderedStackView = null;
  cachedStackEdges = null;
  flatSvgCache.clear();
  runtimePrecomputed.clear();
  claimCache.clear();
  views[st.view] = buildView(facts, curDiv(), pieces);
  M = views[st.view];
  ancCache.clear();
  if (!M.nodes[st.room] && !boxViews().group(st.room))
    st.room = st.sel ? boxViews().containing(st.sel) : ROOT;
  commit(from);
  void render().then(showPanel);
}
function fillViewList() {
  const sel = $("view") as HTMLSelectElement;
  sel.innerHTML =
    D.divisions
      .map(
        (d, i) =>
          `<option value="${i}">${esc(d.division.replace(/^\S+\s+/, ""))}${loaded.has(i) ? " (your file)" : ""}</option>`
      )
      .join("") + `<option value="open">Open a saved grouping file…</option>`;
  sel.value = String(st.view);
}
function showGrouping(index: number) {
  const from = viewLocation();
  st.view = index;
  M = views[index];
  ancCache.clear();
  ($("view") as HTMLSelectElement).value = String(index);
  return goToRoom(entryRoom(), null, false, from);
}
function openGroupingFile() {
  const inp = document.createElement("input");
  inp.type = "file";
  inp.accept = ".json,application/json";
  inp.onchange = async () => {
    const f = inp.files?.[0];
    if (!f) return;
    try {
      const div: Division = JSON.parse(await f.text());
      if (comparison && comparison.picture !== "wanted")
        throw new Error("Choose Wanted design before opening a grouping.");
      if (div.format !== "stack-division/1" || !Array.isArray(div.parts))
        throw new Error("this is not a grouping file (format stack-division/1)");
      div.not_placed ??= [];
      div.levels ??= [];
      div.division = String(div.division ?? f.name);
      const renames = D.partRenames;
      if (renames) {
        for (const entry of [...div.parts, ...div.not_placed]) {
          if (entry.pieces)
            entry.pieces = entry.pieces.map((id) =>
              Object.hasOwn(renames, id) ? renames[id] : id
            );
        }
      }
      const view = buildView(facts, div, pieces);
      D.divisions.push(div);
      views.push(view);
      const i = D.divisions.length - 1;
      loaded.add(i);
      claimCache.clear();
      fillViewList();
      await showGrouping(i);
      toast(
        view.errors.length
          ? `Opened ${f.name}: the grouping check found ${view.errors.length} faults (see “What is not shown”).`
          : `Opened ${f.name}. Every piece is in one group or left out with a reason.`
      );
    } catch (err) {
      toast(`Could not open ${f.name}: ${String((err as Error).message ?? err)}`);
    }
  };
  (window as any).__groupingInput = inp;
  inp.click();
}
function saveDivision() {
  const div = curDiv();
  const blob = new Blob([JSON.stringify(div, null, 2) + "\n"], { type: "application/json" });
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = `${(div.division || "grouping").replace(/[^a-z0-9]+/gi, "-").toLowerCase()}.json`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  toast(`Saved ${a.download}. Send this file back.`);
}

function wireComparison(data: Comparison | undefined) {
  if (!data) return;
  const wanted = D;
  let wantedEdit = false;
  const kinds = data.compared.map(({ kind, name }) => ({
    key: kind,
    kind,
    words: name,
    passed: true,
    quiet: false,
    rows: 0,
    say: null,
    status: "",
    checkedAt: null,
    arrow: wanted.kinds.find((item) => item.kind === kind)?.arrow,
  }));
  const historical = {
    ...wanted,
    kinds,
    builtAt: null,
    nodes: [],
    lines: [],
    gate: [],
    held: [],
    heldBack: [],
    notes: [],
    about: [],
    knownMissing: [],
    boxNotes: {},
    rowNotes: {},
    faultWords: {},
    faultFacts: undefined,
    closureWords: null,
    repo: undefined,
    viewVisibleRows: undefined,
    viewReferenceAreas: undefined,
    viewGrid: wanted.viewVisibleRows
      ? Object.fromEntries(
          Object.entries(wanted.viewGrid ?? {}).filter(
            ([room]) => !Object.hasOwn(wanted.viewVisibleRows!, room)
          )
        )
      : wanted.viewGrid,
    pairWords: Object.fromEntries(
      Object.entries(wanted.pairWords ?? {}).filter(([key]) => !key.includes("|"))
    ),
  };
  let navigation = Promise.resolve();
  let latest = 0;
  const title = $("title").title;
  const stage = $("stage");
  const enqueue = (action: () => Promise<void>) => {
    const step = ++latest;
    stage.setAttribute("aria-busy", "true");
    navigation = navigation
      .then(async () => {
        await rendering;
        if (step === latest) await action();
      })
      .catch((error) => console.error(error))
      .finally(() => {
        if (step === latest) stage.removeAttribute("aria-busy");
      });
  };
  const originalGrouping = wanted.divisions[0];
  const outsideLabel =
    originalGrouping?.parts.find((group) => group.id === "outside")?.name ?? "Outside";
  const ui = comparisonUI(
    data,
    wanted.system,
    comparisonNames(wanted.nodes, originalGrouping, wanted.commit),
    outsideLabel,
    (picture, target) => {
      enqueue(async () => {
        const changed = switchPicture(picture, target);
        if (changed || target) {
          st.room = entryRoom();
          st.focus = st.focusLine = st.sel = null;
          toggleBar(false);
        }
        if (target) {
          if (target.entity === "box") await reveal(target.id);
          else if (M.lines.some(({ id }) => id === target.id)) await follow(target.id);
          else {
            commit();
            await render();
            showPanel();
          }
        } else if (changed) {
          commit();
          await render();
          showPanel();
        }
      });
    }
  );
  function switchPicture(picture: Picture, target?: ChangeTarget) {
    const previousView = ui.view;
    if (ui.picture === "wanted") wantedEdit = st.edit;
    ui.setPicture(picture, target);
    const changed = ui.view !== previousView;
    if (changed) {
      $("svg").replaceChildren();
      D = ui.view ? { ...historical, commit: ui.view.commit } : wanted;
      st.edit = picture === "wanted" && wantedEdit;
      $("title").title = ui.view?.commit ?? title;
      ancCache.clear();
      claimCache.clear();
    }
    M = ui.view ?? views[st.view];
    return changed;
  }
  drawingHooks.boxMark = ui.boxMark;
  drawingHooks.lineMark = (_key, rows) => ui.lineMark(rows ?? [], st.focusLine);
  return {
    get picture() {
      return ui.picture;
    },
    get focus() {
      return ui.focus;
    },
    boxMark: ui.boxMark,
    fullBoxName: ui.fullBoxName,
    boxMarkText: ui.boxMarkText,
    showHistoricalBox: (id: string | null) => {
      if (ui.picture === "wanted") return false;
      const group =
        id &&
        selectionForm &&
        st.room !== id &&
        (M.nodes[id]?.children.length || boxViews().group(id));
      const open =
        group && id
          ? { name: nm(id), action: () => void goToRoom(openingRoom(id), id) }
          : undefined;
      ui.showBoxSource(id, open);
      return true;
    },
    restore: switchPicture,
    enqueue,
  };
}

function stateHash(): string {
  const q = new URLSearchParams();
  q.set("g", String(st.view));
  if (comparison && comparison.picture !== "wanted") {
    q.set("compare", comparison.picture);
    if (comparison.focus)
      q.set(comparison.focus.entity === "box" ? "compareBox" : "compareRow", comparison.focus.id);
  }
  if (st.room !== entryRoom()) q.set("v", st.room);
  if (st.focus) q.set("f", st.focus);
  if (st.focusLine) q.set("l", st.focusLine);
  if (st.sel) q.set("s", st.sel);
  if (st.quiet) q.set("q", "1");
  if (!st.stack && st.room === entryRoom() && !st.focus && !st.focusLine && !st.sel)
    q.set("flat", "1");
  return "#" + q.toString();
}
interface ViewLocation {
  view: number;
  room: string;
  label: string;
}
interface ViewJump {
  view: number;
  room: string;
  from: ViewLocation;
  steps: number;
  line?: string;
}
interface ViewPanelState {
  filter: typeof pairFilter;
  disclosures: ReturnType<typeof disclosureState>;
}
function panelState(): ViewPanelState {
  return { filter: pairFilter, disclosures: disclosureState($("panel")) };
}
function viewName(id: string) {
  return id === ROOT ? "Top view" : nm(id);
}
function viewLocation(): ViewLocation {
  const grouping = ($("view") as HTMLSelectElement).options[st.view].text;
  return { view: st.view, room: st.room, label: `${viewName(st.room)} (${grouping})` };
}
function currentViewJump(): ViewJump | null {
  const jump = viewHistory.get(frame.entry)?.jump;
  if (!jump || jump.view !== st.view || jump.room !== st.room) return null;
  if (jump.from.view === st.view && !M.nodes[jump.from.room] && !boxViews().group(jump.from.room))
    return null;
  return jump;
}
function showViewJump() {
  const jump = currentViewJump();
  const status = $("view-jump-location"),
    back = $("view-jump-back");
  const here = viewLocation().label;
  const sameView = jump?.from.view === st.view && jump?.from.room === st.room;
  const destination = !jump
    ? ""
    : jump.line && st.focusLine === jump.line
      ? `Showing both ends of the connection you chose, in ${here}.`
      : `Now in ${here}.`;
  if (status.textContent !== destination) status.textContent = destination;
  back.hidden = !jump;
  if (jump)
    back.textContent =
      jump.line && sameView ? "Back to the picture before" : `Back to ${jump.from.label}`;
}
const viewHistory = new Map<
  number,
  { jump?: ViewJump; panel?: ViewPanelState; scroll?: { top: number; left: number } }
>();
let applyingHash = false;
function commit(from: ViewLocation | null = null, line?: string) {
  if (applyingHash) return;
  const h = stateHash();
  if (h === frame.hash) return;
  const changesView = from && (line || from.view !== st.view || from.room !== st.room);
  if (changesView) {
    const canvas = $("canvas");
    viewHistory.set(frame.entry, {
      ...viewHistory.get(frame.entry),
      panel: panelState(),
      scroll: { top: canvas.scrollTop, left: canvas.scrollLeft },
    });
  }
  const jump = changesView
    ? { view: st.view, room: st.room, from, steps: 0, ...(line ? { line } : {}) }
    : currentViewJump();
  frame.publishView(h, true);
  viewHistory.set(frame.entry, jump ? { jump: { ...jump, steps: jump.steps + 1 } } : {});
}
function knownBox(id: string | null): id is string {
  return id !== null && (Object.hasOwn(M.nodes, id) || boxViews().group(id) !== undefined);
}

function clearUnknownDrawnSelections() {
  if (st.sel !== null && !knownBox(st.sel) && !viewGroups.has(st.sel)) st.sel = null;
  if (
    st.focus !== null &&
    !lastPairs.some(({ key }) => key === st.focus) &&
    !omittedPairs.some(({ key }) => key === st.focus)
  ) {
    st.focus = null;
  }
}

function readHash() {
  const q = new URLSearchParams(frame.hash.slice(1));
  const savedGroup = Number(q.get("g") ?? 0);
  const group = Number.isInteger(savedGroup) && Object.hasOwn(views, savedGroup) ? savedGroup : 0;
  if (group !== st.view) {
    st.view = group;
    M = views[group];
    ancCache.clear();
    ($("view") as HTMLSelectElement).value = String(group);
  }
  const picture = q.get("compare");
  const box = q.get("compareBox"),
    row = q.get("compareRow");
  const target = box
    ? { entity: "box" as const, id: box }
    : row
      ? { entity: "row" as const, id: row }
      : undefined;
  comparison?.restore(picture === "old" || picture === "new" ? picture : "wanted", target);
  const legacy = q.get("a") ?? q.get("o")?.split("|").filter(knownBox).at(-1);
  const room = q.get("v") ?? q.get("room") ?? legacy ?? entryRoom();
  st.room = knownBox(room) ? room : entryRoom();
  st.open = new Set([ROOT, ...boxViews().path(st.room)]);
  st.focus = q.get("f");
  const line = q.get("l");
  st.focusLine = line !== null && M.lines.some(({ id }) => id === line) ? line : null;
  const selected = q.get("s");
  st.sel =
    knownBox(selected) ||
    (selected !== null &&
      /^(?:@quiet|@outside:(?:left|right|bottom):\d+|@selection:(?:inside|left|right|both|bottom|quiet))$/.test(
        selected
      ))
      ? selected
      : null;
  st.quiet = q.get("q") === "1";
  const hasExplicitFlat =
    q.has("v") ||
    q.has("room") ||
    q.has("f") ||
    q.has("l") ||
    q.has("s") ||
    q.has("a") ||
    q.has("o") ||
    q.get("flat") === "1";
  st.stack = !hasExplicitFlat;
}
function restoreView(hash: string) {
  const focusPath = document.activeElement === $("view-jump-back");
  const entry = frame.entry;
  const { panel, scroll } = viewHistory.get(entry) ?? {};
  const apply = async () => {
    if (frame.entry !== entry || frame.hash !== hash) return;
    applyingHash = true;
    readHash();
    applyingHash = false;
    await render();
    if (frame.entry !== entry || frame.hash !== hash) return;
    clearUnknownDrawnSelections();
    showPanel(false, panel);
    if (scroll) {
      const canvas = $("canvas");
      canvas.scrollTop = scroll.top;
      canvas.scrollLeft = scroll.left;
      syncPinnedFrame();
    }
    if (focusPath) $("viewpath").focus({ preventScroll: true });
  };
  if (comparison) comparison.enqueue(apply);
  else void apply();
}
function toast(s: string) {
  const t = $("toast");
  t.textContent = s;
  t.hidden = false;
  clearTimeout((toast as any).t);
  (toast as any).t = setTimeout(() => (t.hidden = true), 2600);
}
async function copyView() {
  const url = frame.viewURL();
  try {
    await navigator.clipboard.writeText(url);
    toast("Link to this view copied.");
  } catch {
    const ta = document.createElement("textarea");
    ta.value = url;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    ta.remove();
    toast("Link to this view copied.");
  }
}

function wireViewKeys() {
  $("canvas").addEventListener("keydown", (event) => {
    if (event.key !== "Enter" && event.key !== " ") return;
    const target = (event.target as Element).closest("#svg .node, #svg .edge");
    if (!target) return;
    event.preventDefault();
    target.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
  window.addEventListener("keydown", (event) => {
    const typing = (event.target as Element).closest("input, textarea, select");
    if (event.altKey && (event.key === "ArrowLeft" || event.key === "ArrowRight")) {
      event.preventDefault();
      frame.moveHistory(event.key === "ArrowLeft" ? -1 : 1);
    } else if (event.key === "Escape" && !typing) {
      if (!$("bar").hidden) toggleBar(false);
      else if (st.sel || st.focus || st.focusLine) {
        st.sel = st.focus = st.focusLine = null;
        commit();
        const svg = $("svg");
        for (const n of svg.querySelectorAll("g.node.sel")) n.classList.remove("sel");
        for (const e of svg.querySelectorAll("g.edge.focus")) e.classList.remove("focus");
        retrace(svg);
        railHandle?.highlightBox(null);
        showPanel();
      } else if (!st.stack) {
        const path = boxViews().path(st.room);
        if (path.length > 1) void goToRoom(path[path.length - 2], null);
        else returnToStack();
      }
    }
  });
}

let refreshSearch = () => {};
function wireSearch() {
  const inp = $("search") as HTMLInputElement;
  const fullPlaceholder = inp.placeholder;
  const compact = window.matchMedia("(max-width: 1399px)");
  const sizePlaceholder = () => {
    inp.placeholder = compact.matches ? "Find a box" : fullPlaceholder;
  };
  sizePlaceholder();
  compact.addEventListener("change", sizePlaceholder);
  const res = $("results");
  let hits: string[] = [];
  let on = 0;
  let searchModel: ViewModel | null = null;
  let replacingResults = false;
  const positionResults = () => {
    res.style.left = "0";
    res.style.width = "";
    const popup = res.getBoundingClientRect();
    const limit = document.documentElement.clientWidth;
    let left = Math.min(popup.left, limit - popup.width - 8);
    if (st.sel) {
      const id = CSS.escape(st.sel);
      const target =
        $("svg").querySelector(`g.node[data-id="${id}"] > rect.box`) ??
        $("svg")
          .querySelector(`rect.view-frame[data-id="${id}"]`)
          ?.parentElement?.querySelector(".view-frame-name");
      const rect = target?.getBoundingClientRect();
      const canvas = $("canvas").getBoundingClientRect();
      if (
        rect &&
        rect.bottom > Math.max(canvas.top, popup.top) &&
        rect.top < Math.min(canvas.bottom, popup.bottom) &&
        rect.left < left + popup.width + 8 &&
        rect.right > left - 8
      ) {
        const leftSpace = rect.left - 16,
          rightSpace = limit - rect.right - 16;
        const right = rightSpace >= popup.width || rightSpace >= leftSpace;
        const width = Math.min(popup.width, right ? rightSpace : leftSpace);
        if (width > 0) {
          res.style.width = `${width}px`;
          left = right ? rect.right + 8 : rect.left - width - 8;
        }
      }
    }
    res.style.left = `${left - popup.left}px`;
  };
  const renderResults = () => {
    const rows = hits.map((id, i) => {
      const v = M.nodes[id];
      const path = ancestors(id)
        .slice(1, -1)
        .map((a) => M.nodes[a].name)
        .join(" › ");
      return `<div data-i="${i}" class="${i === on ? "on" : ""}">${esc(v.name)} <span class="k">${esc(v.division ? "group" : v.kind)}${path ? ` · in ${esc(path)}` : ""}</span></div>`;
    });
    replacingResults = true;
    res.innerHTML = panelRows(rows, "result", on) || `<div class="k">no box with that name</div>`;
    replacingResults = false;
    for (const row of res.querySelectorAll<HTMLDivElement>("[data-i]")) {
      row.onmousedown = (event) => {
        event.preventDefault();
        pick(Number(row.dataset.i));
      };
    }
    const fold = res.querySelector<HTMLDetailsElement>("[data-list-fold]");
    if (fold)
      fold.ontoggle = () => {
        if (fold.open || !fold.isConnected || !fold.querySelector(".on")) return;
        const focused = fold.contains(document.activeElement);
        renderResults();
        if (focused) res.querySelector<HTMLElement>("summary")?.focus();
      };
  };
  const show = () => {
    searchModel = M;
    const q = inp.value.trim().toLowerCase();
    if (q.length < 2) {
      hits = [];
      res.hidden = true;
      return;
    }
    const all = Object.values(M.nodes).filter(
      (v) => v.id !== ROOT && (v.name.toLowerCase().includes(q) || v.id.toLowerCase().includes(q))
    );
    const rank = (v: ViewNode) => {
      const name = v.name.toLowerCase(),
        id = v.id.toLowerCase();
      if (name === q) return 0;
      if (id === q || id.split(/[:/]/).at(-1) === q) return 1;
      if (name.startsWith(q)) return 2;
      return 3;
    };
    all.sort(
      (a, b) =>
        rank(a) - rank(b) ||
        Number(!a.division) - Number(!b.division) ||
        a.name.length - b.name.length
    );
    hits = all.map((v) => v.id);
    on = 0;
    renderResults();
    res.hidden = false;
    positionResults();
  };
  refreshSearch = () => {
    if (res.hidden) return;
    if (searchModel !== M) show();
    else positionResults();
  };
  $("canvas").addEventListener("scroll", refreshSearch, { passive: true });
  const pick = (i: number) => {
    if (searchModel !== M) {
      show();
      return;
    }
    const id = hits[i];
    if (!id || !M.nodes[id]) return;
    res.hidden = true;
    inp.blur();
    void reveal(id, true, true, viewLocation());
  };
  window.addEventListener("keydown", (e) => {
    if (
      e.key !== "/" ||
      e.altKey ||
      e.ctrlKey ||
      e.metaKey ||
      (e.target as Element).closest("input, textarea, select, [contenteditable]")
    )
      return;
    e.preventDefault();
    inp.value = "";
    inp.focus();
    show();
  });
  inp.addEventListener("input", show);
  inp.addEventListener("click", show);
  inp.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      on = Math.max(0, Math.min(hits.length - 1, on + (e.key === "ArrowDown" ? 1 : -1)));
      res.querySelector("[data-i].on")?.classList.remove("on");
      const active = res.querySelector<HTMLElement>(`[data-i="${on}"]`);
      active?.classList.add("on");
      const fold = active?.closest("details");
      if (fold) fold.open = true;
      active?.scrollIntoView({ block: "nearest" });
      e.preventDefault();
    } else if (e.key === "Enter" && !res.hidden) {
      e.preventDefault();
      pick(on);
    }
  });
  const closeOnBlur = (event: FocusEvent) => {
    const next = event.relatedTarget;
    if (!replacingResults && next !== inp && !(next instanceof Node && res.contains(next)))
      res.hidden = true;
  };
  inp.addEventListener("focusout", closeOnBlur);
  res.addEventListener("focusout", closeOnBlur);
}

function runChecks() {
  const svg = $("svg");
  const faults: string[] = [];
  const texts = [...svg.querySelectorAll<SVGTextElement>("text")].filter((t) =>
    (t.textContent ?? "").trim()
  );
  const boxes = texts.map((t) => ({ t, b: t.getBBox(), owner: t.parentElement! }));
  for (const { t, b, owner } of boxes) {
    const size = parseFloat(getComputedStyle(t).fontSize);
    if (size < 11) faults.push(`small text ${size}px: ${t.textContent}`);
    const node = owner.classList.contains("top")
      ? svg.querySelector(`g.node[data-id="${CSS.escape(owner.dataset.for ?? "")}"]`)
      : owner;
    if (node?.classList.contains("node")) {
      const r = (node.querySelector("rect.box") as SVGGraphicsElement).getBBox();
      if (
        b.x < r.x ||
        b.x + b.width > r.x + r.width + 0.5 ||
        b.y < r.y ||
        b.y + b.height > r.y + r.height + 0.5
      )
        faults.push(`text over the edge of its box: ${t.textContent}`);
    }
  }
  const vb = (svg.getAttribute("viewBox") ?? "0 0 0 0").split(" ").map(Number);
  for (const { t, b } of boxes) {
    const x = b.x,
      y = b.y;
    if (x < 0 || y < 0 || x + b.width > vb[2] + 0.5 || y + b.height > vb[3] + 0.5)
      faults.push(`text past the edge of the picture: ${t.textContent}`);
  }
  const hit = (a: DOMRect, b: DOMRect) =>
    a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
  const labels = boxes.filter((x) => x.owner.classList.contains("edge"));
  for (let i = 0; i < labels.length; i++)
    for (let j = i + 1; j < labels.length; j++)
      if (hit(labels[i].b, labels[j].b))
        faults.push(`label over label: ${labels[i].t.textContent} / ${labels[j].t.textContent}`);
  const closed = [...svg.querySelectorAll<SVGGElement>(".node.closed, .node.more")].map((g) => ({
    id: g.dataset.id!,
    b: (g.querySelector("rect.box") as SVGGraphicsElement).getBBox(),
  }));
  for (const lb of labels)
    for (const c of closed)
      if (hit(lb.b, c.b)) faults.push(`label over box: ${lb.t.textContent} / ${nm(c.id)}`);
  const nodeTexts = boxes.filter((x) => x.owner.classList.contains("node"));
  for (let i = 0; i < nodeTexts.length; i++)
    for (let j = i + 1; j < nodeTexts.length; j++)
      if (nodeTexts[i].owner !== nodeTexts[j].owner && hit(nodeTexts[i].b, nodeTexts[j].b))
        faults.push(
          `box text over box text: ${nodeTexts[i].t.textContent} / ${nodeTexts[j].t.textContent}`
        );
  const over = new Set<string>();
  for (const eg of svg.querySelectorAll<SVGGElement>(".edge")) {
    const d = eg.querySelector("path.l")!.getAttribute("d") ?? "";
    const pts = [...d.matchAll(/([ML])([-\d.]+),([-\d.]+)/g)].map((m) => ({
      c: m[1],
      x: +m[2],
      y: +m[3],
    }));
    for (let i = 1; i < pts.length; i++) {
      if (pts[i].c === "M") continue;
      const a = pts[i - 1],
        b = pts[i];
      const seg = new DOMRect(
        Math.min(a.x, b.x) - 0.5,
        Math.min(a.y, b.y) - 0.5,
        Math.abs(a.x - b.x) + 1,
        Math.abs(a.y - b.y) + 1
      );
      for (const tb of boxes) {
        if (tb.owner.isSameNode(eg) || !hit(seg, tb.b)) continue;
        if (tb.owner.classList.contains("top")) over.add(tb.t.textContent ?? "");
        else faults.push(`line through text: ${eg.dataset.id} / ${tb.t.textContent}`);
      }
    }
  }
  (window as any).__check = {
    faults,
    over: [...over],
    boxes: closed.length,
    lines: lastPairs.length,
    moved: null,
    at: performance.now(),
  };
  $("check").textContent = faults.length ? faults.join("\n") : "no overlap faults";
}

function lineLegend(): string {
  const words = [
    ...new Set(
      D.kinds
        .filter((kind) => kind.passed)
        .map((kind) => {
          const noun = D.countNouns?.[kind.kind];
          return noun ? `${noun}s` : plainKind(kind);
        })
    ),
  ].sort((a, b) => a.localeCompare(b));
  const unchecked = uncheckedDrawn().length ? `<p data-unchecked-key>${uncheckedKeyHtml}</p>` : "";
  return `<details id="line-legend"><summary>Line kinds and arrows</summary><p>Arrowheads and ↑ ↓ ← → show the direction of the connection named in the label. A dash (—) means the direction is not drawn.</p>${unchecked}${
    words.length
      ? `${panelList(
          words.map((word) => `<li>${esc(word)}</li>`),
          "kind"
        )}`
      : ""
  }${D.faultStopKinds?.length ? "<p>A monitor fault rule shows which program a fault can affect. The monitor applies the rule.</p>" : ""}</details>`;
}

export async function startExplorer(parent: ExplorerFrame) {
  frame = parent;
  D = await decode<Data>(await frame.data);
  document.title = `${D.system} explorer`;
  $("phone-arrow-key").textContent =
    D.arrowKey ??
    "Arrowheads show the direction of a connection. A dash means no direction is drawn.";
  $("phone-unchecked-key").innerHTML = uncheckedKeyHtml;
  for (const [room, rows] of Object.entries(D.viewVisibleRows ?? {}))
    visibleRowsByRoom.set(room, new Set(rows));
  selectionLimit = D.drawLimit ?? selectionLimit;
  for (const k of D.kinds) kindByKey.set(k.key, k);
  facts = {
    format: D.format,
    system: D.system,
    commit: D.commit,
    builtAt: D.builtAt,
    builtBy: null,
    sourceRoot: null,
    nodes: D.nodes,
    lines: D.lines,
    gate: D.gate,
    heldBack: D.heldBack,
    dropped: 0,
    notes: D.notes,
  };
  pieces = D.candidates.map(([id, parent]) => ({ id, parent }));
  views = D.divisions.map((d) => buildView(facts, d, pieces));
  M = views[0];
  const r = D.repo;
  $("title").title = r
    ? `main ${r.short}, committed on ${dateText(r.date)}. The code may have changed since.`
    : "";
  const compactCommit = (r?.short ?? D.commit ?? "").slice(0, 7);
  const compactDate = dateText(r?.date ?? D.builtAt, true);
  $("title").innerHTML =
    `<b>${esc(D.system)}</b><span class="meta meta-full" title="The date of this commit. The code may have changed since.">${r ? `main ${esc(r.short)}, ${esc(dateText(r.date))}` : esc((D.commit ?? "").slice(0, 12))}</span><span class="meta meta-compact">${esc([compactCommit, compactDate].filter(Boolean).join(", "))}</span>`;
  $("intro").innerHTML = `<button class="x" id="introx" title="Close (comes back with ?)">×</button>
    <p class="help-summary">Open a box to see its parts. Click a line to see the connections and their sources.</p><div class="help-details" hidden><div><b>What this is:</b> the parts of ${esc(D.system)} and their connections, from its code and build. ${D.drawnRule ? "A kind of connection is drawn only once it has passed its checks." : "A kind of connection is drawn only once a sample was checked."}${uncheckedRule() ? ` <span data-unchecked-rule>${esc(uncheckedRule())}</span>` : ""}</div>
    <div><b>Click</b> a box to open it, a line to see its connections down to the file and line where there is one. The path goes back up. “/” finds a box. Alt+← goes back.</div>
    <div><b>Marks:</b> <span class="mark-solid"></span> from the code · <span class="mark-dash"></span> a group that an agent proposed (you can change it) · <span class="mark-agent">purple italic</span>: words that an agent wrote · ${lineLegend()}</div></div>`;
  const helpDetails = $("intro").querySelector<HTMLElement>(".help-details")!;
  const toggleHelp = (show: boolean) => {
    helpYield = 0;
    $("intro").hidden = false;
    helpDetails.hidden = !show;
    $("help").setAttribute("aria-expanded", String(show));
    $("help").classList.toggle("on", show);
  };
  $("introx").onclick = () => {
    if (helpDetails.hidden) $("intro").hidden = true;
    else toggleHelp(false);
  };
  $("help").onclick = () => toggleHelp(helpDetails.hasAttribute("hidden"));
  if (D.pictureNotice) {
    const notice = document.createElement("p");
    notice.id = "picture-notice";
    notice.setAttribute("role", "note");
    const [, first, rest] = D.pictureNotice.match(/^(.+?[.!?])\s+(\S.*)$/s) ?? [
      undefined,
      D.pictureNotice,
      "",
    ];
    const lead = document.createElement("strong");
    lead.textContent = first!;
    notice.append(lead, ...(rest ? [" ", rest] : []));
    document.querySelector("main")!.before(notice);
    if ($("canvas").clientHeight < (D.referenceArea ?? defaultReferenceArea).height) {
      helpYield = $("intro").offsetHeight;
      $("intro").hidden = true;
    }
  }
  $("notshown").onclick = () => toggleBar();
  document.addEventListener(
    "pointerdown",
    (e) => {
      const t = e.target as Node;
      if (!$("bar").hidden && !$("bar").contains(t) && !$("notshown").contains(t)) toggleBar(false);
    },
    true
  );
  const sel = $("view") as HTMLSelectElement;
  fillViewList();
  sel.onchange = () => {
    toggleBar(false);
    if (sel.value === "open") {
      sel.value = String(st.view);
      openGroupingFile();
      return;
    }
    void showGrouping(Number(sel.value));
  };
  $("collapse").onclick = () => {
    if (st.stack) stackCallbacks().onOpenRoom(entryRoom(), null);
    else returnToStack();
  };
  const panelBtn = $("panel-toggle");
  panelBtn.onclick = () => setPanelOpen(panelBtn.getAttribute("aria-expanded") !== "true");
  const menu = document.getElementById("top-menu") as HTMLDetailsElement | null;
  if (menu) {
    document.addEventListener(
      "pointerdown",
      (e) => {
        if (menu.open && !menu.contains(e.target as Node)) menu.open = false;
      },
      true
    );
    menu.addEventListener("click", (e) => {
      if ((e.target as Element).closest("button")) menu.open = false;
    });
  }
  $("view-jump-back").onclick = () => {
    const jump = currentViewJump();
    if (jump) frame.moveHistory(-jump.steps);
  };
  $("back").onclick = () => frame.moveHistory(-1);
  $("fwd").onclick = () => frame.moveHistory(1);
  $("share").onclick = () => void copyView();
  $("edit").onclick = () => {
    toggleBar(false);
    if (st.edit) {
      saveDivision();
      return;
    }
    st.edit = true;
    editSnap = { divs: D.divisions.map((d) => structuredClone(d)), edited: new Set(edited) };
    $("edit").textContent = "Save grouping";
    $("edit").classList.add("on");
    $("cancel").hidden = false;
    toast("Drag a box onto a dashed box to move it. Select a dashed box to rename it.");
    void render().then(showPanel);
  };
  $("cancel").onclick = () => {
    if (!st.edit || !editSnap) return;
    editSnap.divs.forEach((d, i) => {
      D.divisions[i] = d;
    });
    edited.clear();
    for (const x of editSnap.edited) edited.add(x);
    editSnap = null;
    st.edit = false;
    $("edit").textContent = "Edit grouping";
    $("edit").classList.remove("on");
    $("cancel").hidden = true;
    claimCache.clear();
    for (let i = 0; i < D.divisions.length && i < views.length; i++)
      views[i] = buildView(facts, D.divisions[i], pieces);
    M = views[st.view];
    ancCache.clear();
    st.open = new Set([...st.open].filter((x) => M.nodes[x]));
    if (st.sel && !M.nodes[st.sel]) st.sel = null;
    st.focus = null;
    commit();
    toast("Your changes to the grouping are dropped.");
    void render().then(showPanel);
  };
  wireViewKeys();
  wireSearch();
  fitPhoneDiagram = wireDiagramZoom(
    $("canvas"),
    $("diagram-zoom-out") as HTMLButtonElement,
    $("diagram-zoom-in") as HTMLButtonElement,
    phoneWidth
  );
  comparison = wireComparison(D.comparison);
  $("canvas").addEventListener("scroll", syncPinnedFrame, { passive: true });
  applyingHash = true;
  readHash();
  applyingHash = false;
  const fresh = !frame.hash;
  if (fresh) frame.publishView(stateHash(), false);
  frame.onRestore(restoreView);
  if (document.fonts?.ready)
    await Promise.race([document.fonts.ready, new Promise((r) => setTimeout(r, 200))]);
  await render(true);
  clearUnknownDrawnSelections();
  showPanel();
  phoneWidth.addEventListener("change", () => {
    syncRoomPanel();
    updatePhonePanelTitle();
  });
  const resize = new ResizeObserver(() => {
    void render().then(() => {
      if (lastPanelHash !== frame.hash) showPanel();
    });
  });
  resize.observe($("stage"));
}
(window as any).__explorer = {
  drawingHooks,
  sourceExcerpt: (cite: Cite & { file: string }, target: string) =>
    showCode(cite.file, cite.line ?? 1, target, sourceExcerptKey(cite), false),
  clickBox: (id: string) => clickBox(id),
  exportPrecomputed: () => Object.fromEntries(runtimePrecomputed.entries()),
  openRoomDirect: async (room: string) => {
    st.stack = false;
    st.room = room;
    st.sel = st.focus = st.focusLine = null;
    st.quiet = false;
    await render();
  },
  pairs: () =>
    lastPairs.map((p) => ({
      key: p.key,
      ab: p.ab?.label ?? null,
      ba: p.ba?.label ?? null,
      un: p.un?.label ?? null,
      n: pairCount(p),
    })),
  pairRows: (unbundle = false) => {
    if (unbundle) visibleTree(true);
    const rows = computePairs().map((p) => ({
      key: p.key,
      ids: bundlesOf(p)
        .flatMap((b) => b.lines.map((l) => l.id))
        .sort(),
    }));
    if (unbundle) {
      visibleTree();
      computePairs();
    }
    return rows;
  },
  focus: async (key: string) => {
    st.focus = key;
    commit();
    await render();
    showPanel();
  },
  follow,
  reveal,
  state: () => ({
    room: st.room,
    open: [...st.open],
    focus: st.focus,
    sel: st.sel,
    zoom: 1,
    hash: frame.hash,
  }),
  idle: () => rendering,
  roomList: () =>
    boxViews()
      .rooms()
      .map((room) => ({ room, name: room === ROOT ? "Top view" : nm(room) })),
  ancestors: (id: string) =>
    M.nodes[id] ? ancestors(id) : boxViews().group(id) ? boxViews().path(id) : null,
  partnerCheck: (id: string) => {
    const { out, inn, both } = partners(id);
    const inside = (x: string) => ancestors(x).includes(id);
    return {
      out: [...out.entries()].map(([k, e]) => `${nm(k)} ${e.n}`),
      outSum: [...out.values()].reduce((s, e) => s + e.n, 0),
      outRows: M.lines.filter((l) => hasHead(l) && inside(l.from) && !inside(l.to)).length,
      in: [...inn.entries()].map(([k, e]) => `${nm(k)} ${e.n}`),
      inSum: [...inn.values()].reduce((s, e) => s + e.n, 0),
      inRows: M.lines.filter((l) => hasHead(l) && inside(l.to) && !inside(l.from)).length,
      both: [...both.entries()].map(([k, e]) => `${nm(k)} ${e.n}`),
      bothSum: [...both.values()].reduce((s, e) => s + e.n, 0),
      bothRows: M.lines.filter((l) => !hasHead(l) && inside(l.to) !== inside(l.from)).length,
    };
  },
  titleCheck: (oldRule = false) => {
    const bad: string[] = [];
    let boxes = 0,
      forms = 0;
    views.forEach((V, vi) => {
      const names = new Set(Object.values(V.nodes).map((x) => x.name));
      for (const x of Object.values(V.nodes)) {
        if (x.id === ROOT) continue;
        boxes++;
        for (const c of [
          boxTitle(x, false),
          ...titleCandidates(x, boxTitle(x, true), oldRule, names),
        ]) {
          if (c.replace(/^[▾▸] /, "") === x.name) continue;
          forms++;
          const bare = c.replace(/^[▾▸] /, "");
          const pieces = bare
            .split("…")
            .map((s) => s.trim())
            .filter(Boolean);
          const fileFirst =
            bare.includes(" — ") && x.name === `${bare.split(" — ")[1]}/${bare.split(" — ")[0]}`;
          const rootFile = x.name === `/${bare}`;
          if (
            !bare.includes("…") &&
            !fileFirst &&
            !rootFile &&
            !(x.division && x.name.startsWith(`${bare}: `))
          )
            bad.push(`${vi} ${x.id}: "${c}" is cut with no mark`);
          for (const s of pieces)
            if (s !== x.name && names.has(s))
              bad.push(`${vi} ${x.id}: "${c}" reads as another box's name "${s}"`);
        }
      }
    });
    return { boxes, forms, bad: bad.length, examples: bad.slice(0, 8) };
  },
  inspectPanels: async (
    request: {
      boxes?: string[];
      lines?: string[];
      room?: string;
      quiet?: boolean;
      drawn?: boolean;
    },
    visit: (kind: string, id: string, rows: string[], render: () => void) => Promise<void>
  ) => {
    const save = { ...st };
    try {
      st.focus = st.focusLine = st.sel = null;
      if (request.boxes)
        for (const id of request.boxes) {
          if (!M.nodes[id]) throw new Error(`Unknown box ${id}`);
          st.room = M.nodes[id].children.length ? id : boxViews().containing(id);
          st.sel = id;
          await visit("box", id, [], () => showNode(id));
        }
      if (request.lines)
        for (const id of request.lines) {
          st.focusLine = id;
          await visit("line", id, [id], () => showPanelInner(false));
        }
      if (request.room !== undefined || request.drawn) {
        const inspectProjection = async (pairs: Pair[]) => {
          const groups = new Set([...viewChildren, ...viewOutside, ...viewGroups.keys()]);
          for (const id of groups)
            if (!M.nodes[id]) {
              const members = membersOf(id);
              if (!members) continue;
              st.sel = id;
              await visit("group", id, members, () => showPanelInner(false));
            }
          st.sel = null;
          for (const pair of pairs) {
            const ids = bundlesOf(pair).flatMap((bundle) => bundle.lines.map((line) => line.id));
            await visit("pair", pair.key, ids, () => showPair(pair));
          }
        };
        if (request.drawn) await inspectProjection(lastPairs);
        else {
          st.room = request.room!;
          st.quiet = !!request.quiet;
          visibleTree();
          if (st.room !== request.room) throw new Error(`Unknown room ${request.room}`);
          await inspectProjection(computePairs());
          visibleTree(true);
          const pairs = computePairs(st.quiet, false);
          await inspectProjection(pairs);
          const contacts = new Map<string, number>();
          for (const { a, b } of pairs) {
            contacts.set(a, (contacts.get(a) ?? 0) + 1);
            contacts.set(b, (contacts.get(b) ?? 0) + 1);
          }
          return [...new Set([...viewChildren, ...viewOutside])].filter(
            (id) => (contacts.get(id) ?? 0) > selectionLimit
          );
        }
      }
    } finally {
      Object.assign(st, save);
      if (!request.drawn && request.room !== undefined) {
        visibleTree();
        computePairs();
      }
      showPanel();
    }
  },
  viewCases: (vi: number, quiet = true) => {
    const model = M,
      save = { ...st };
    try {
      M = views[vi];
      ancCache.clear();
      st.view = vi;
      st.quiet = quiet;
      st.focusLine = st.sel = null;
      return boxViews()
        .rooms()
        .map((room) => {
          st.room = room;
          visibleTree();
          return {
            room: room === ROOT ? "" : room,
            opens: openingRoom(room),
            boxes: [
              ...viewChildren.map((id) => ({ id, sector: "inside", members: membersOf(id) })),
              ...viewOutside.map((id) => ({ id, sector: "outside", members: membersOf(id) })),
            ],
            pairs: computePairs().map((pair) => ({
              id: pair.key,
              rows: bundlesOf(pair).flatMap((bundle) => bundle.lines.map((row) => row.id)),
            })),
          };
        });
    } finally {
      M = model;
      Object.assign(st, save);
      ancCache.clear();
      visibleTree();
      computePairs();
    }
  },
  groups: (vi: number) => {
    const save = M;
    M = views[vi];
    ancCache.clear();
    const out = Object.values(M.nodes)
      .filter((v) => v.division && v.children.length && v.id !== ROOT)
      .map((v) => ({ id: v.id, open: ancestors(v.id).filter((a) => a !== ROOT) }));
    M = save;
    ancCache.clear();
    return out;
  },
  enumerate: () => {
    const save = { ...st };
    const model = M;
    st.focusLine = st.sel = null;
    const out: any[] = [];
    const seen = new Set<string>();
    views.forEach((view, vi) => {
      M = view;
      ancCache.clear();
      st.view = vi;
      const rooms = boxViews().rooms();
      for (const quiet of [false, true])
        for (const b of rooms) {
          st.room = b;
          st.quiet = quiet;
          visibleTree();
          for (const p of computePairs())
            for (const bd of bundlesOf(p)) {
              const ids = bd.lines.map((l) => l.id).sort();
              const label = pairLabel(p) ?? bd.label;
              const key = `${vi}|${bd.from}|${bd.to}|${label}|${ids.join(",")}`;
              if (seen.has(key)) continue;
              seen.add(key);
              const kinds = [...new Set(bd.lines.map((l) => kindOf(l).kind))];
              out.push({
                division: D.divisions[vi].division,
                opened: b === ROOT ? null : b,
                opened_name: b === ROOT ? null : nm(b),
                level: boxViews().path(b).length - 1,
                open_boxes: [...st.open].filter((x) => x !== ROOT),
                from_box: bd.from,
                to_box: bd.to,
                from_box_name: nm(bd.from),
                to_box_name: nm(bd.to),
                direction: bd.undirected ? "none" : "from_box to to_box",
                kinds,
                label,
                label_is_written_words: bd.agent,
                quiet: bd.lines.every(quietInView),
                into_helpers:
                  !!M.nodes[bd.to]?.helpers || ancestors(bd.to).some((a) => M.nodes[a]?.helpers),
                row_count: ids.length,
                row_ids: ids,
              });
            }
        }
    });
    Object.assign(st, save);
    M = model;
    ancCache.clear();
    visibleTree();
    computePairs();
    return out;
  },
  inject: (kind: string) => {
    const svg = $("svg");
    const labels = [...svg.querySelectorAll<SVGTextElement>(".edge text")];
    const titles = [...svg.querySelectorAll<SVGTextElement>(".node .name")];
    if (kind === "label-over-label" && labels.length > 1) {
      labels[1].setAttribute("x", labels[0].getAttribute("x")!);
      labels[1].setAttribute("y", labels[0].getAttribute("y")!);
    } else if (kind === "line-through-title" && titles.length) {
      const b = titles[0].getBBox();
      const eg = svg.querySelector(".edge path.l");
      if (eg)
        eg.setAttribute(
          "d",
          `${eg.getAttribute("d")} M${b.x - 10},${b.y + b.height / 2} L${b.x + b.width + 10},${b.y + b.height / 2}`
        );
    } else if (kind === "text-over-edge" && titles.length) {
      titles[0].textContent =
        titles[0].textContent + " — a much longer name than the box was made for";
    } else if (kind === "past-edge" && titles.length) {
      const vb = ($("svg").getAttribute("viewBox") ?? "0 0 0 0").split(" ").map(Number);
      titles[0].setAttribute("x", String(vb[2] - 20));
    } else if (kind === "small-text" && titles.length) {
      titles[0].style.fontSize = "8px";
    }
    runChecks();
    return (window as any).__check.faults;
  },
};
