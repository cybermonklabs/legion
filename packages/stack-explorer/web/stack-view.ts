import { ROOT, type ViewModel, type ViewNode } from "../src/model";
import type { PageWords } from "../src/page-words";
import { NOT_PLACED_YET } from "../src/unplaced";

const NS = "http://www.w3.org/2000/svg";
const COS = 0.8660254;
const SIN = 0.5;

const INK = {
  paper: "#FFFFFF",
  ground: "#D9EEFC",
  groundDeep: "#B5DCF7",
  grid: "#D5DAE1",
  edge: "rgba(26,26,26,0.72)",
  ink: "#1A1A1A",
  soft: "#525B66",
  blue: "#1F5FBF",
  blue75: "#5787CF",
  bluePale: "#EAF4FD",
  routeQuiet: "#24477A",
  orange: "#DC3A00",
  tested: "#D16E30",
  pinLeft: "#E49A6B",
  pinRight: "#F2C7A9",
  sideLeft: "#E6E9EE",
  sideRight: "#F3F5F8",
  agent: "#6B3FA0",
};

export interface StackEdge {
  key?: string;
  from: string;
  to: string;
  bi?: boolean;
  un?: boolean;
  label?: string;
  agentLabel?: boolean;
  partId?: string;
}

export interface TopLayoutData {
  width: number;
  height: number;
  cards: Record<string, { x: number; y: number; w: number; h: number }>;
  routes: Record<string, [number, number][]>;
}

export interface StackLevelCounts {
  parts: number;
  pieces: number;
  depth2Internal: number;
  depth2Outside: number;
  depth2Other: number;
  leaves: number;
  blueLeaves: number;
  whiteLeaves: number;
  leafSummary: string;
  leafColorKey: string;
  blueLegend: string;
  primaryPartId: string;
  primaryPartName: string;
  connections: number;
  sourceFiles: number;
  level2Title: string;
  level3Title: string;
}

export interface StackMorphSnapshot {
  levelIdx: number;
  slabRect: DOMRect;
  stackRect: DOMRect;
  blockRects: Map<string, DOMRect>;
}

export interface StackCallbacks {
  onOpenRoom: (roomId: string, selId: string | null, morph?: StackMorphSnapshot | null) => void;
  onReturnToStack: () => void;
  onGoUpTo: (roomId: string) => void;
  getNodeDescription: (id: string) => string;
  isAgentName: (node: ViewNode) => boolean;
  isHoverGated: () => boolean;
}

export interface StackContext {
  model: ViewModel;
  systemName: string;
  commitShort: string;
  viewGrid?: Record<string, string[][]>;
  stackSlots?: PageWords["stackSlots"];
  sourceFileCount: number;
  outsideKinds: string[];
  topEdges: StackEdge[];
  pieceEdges: StackEdge[];
  topLayout?: TopLayoutData | null;
}

function svgEl<K extends keyof SVGElementTagNameMap>(
  tag: K,
  attrs: Record<string, string | number>,
  parent?: Element | null,
  text?: string
): SVGElementTagNameMap[K] {
  const node = document.createElementNS(NS, tag);
  for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, String(v));
  if (text !== undefined) node.textContent = text;
  if (parent) parent.appendChild(node);
  return node;
}

function iso(ox: number, oy: number, a: number, u: number, v: number, z = 0): [number, number] {
  return [ox + (u - v) * a * COS, oy + (u + v) * a * SIN - z];
}

function pts(coords: [number, number][]): string {
  return coords.map(([x, y]) => x.toFixed(1) + "," + y.toFixed(1)).join(" ");
}

function escHtml(s: string): string {
  return s.replace(
    /[&<>"]/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]!
  );
}

function addArrowMarkers(svg: SVGSVGElement, prefix: string) {
  const defs = svgEl("defs", {}, svg);
  const mk = (id: string, color: string, size: number) => {
    const m = svgEl(
      "marker",
      {
        id,
        viewBox: "0 0 8 8",
        refX: "6.8",
        refY: "4",
        markerWidth: size,
        markerHeight: size,
        orient: "auto-start-reverse",
        markerUnits: "userSpaceOnUse",
      },
      defs
    );
    svgEl("path", { d: "M0.8,1.1 L7.2,4 L0.8,6.9 Z", fill: color }, m);
  };
  mk(prefix + "-q", INK.routeQuiet, 7.2);
  mk(prefix + "-lit", INK.orange, 8.8);
  mk(prefix + "-q2", "rgba(36,71,122,0.55)", 4.6);
  mk(prefix + "-lit2", INK.orange, 6.2);
}

function drawSlabPlate(
  parent: Element,
  ox: number,
  oy: number,
  a: number,
  U: number,
  V: number,
  thick: number,
  opts: {
    topFill?: string;
    leftFill?: string;
    rightFill?: string;
    stroke?: string;
    strokeWidth?: number;
    gridStep?: number;
    gridColor?: string;
  } = {}
) {
  const topFill = opts.topFill ?? INK.paper;
  const leftFill = opts.leftFill ?? INK.ground;
  const rightFill = opts.rightFill ?? INK.groundDeep;
  const stroke = opts.stroke ?? INK.edge;
  const sw = opts.strokeWidth ?? 1.2;

  const p00 = iso(ox, oy, a, 0, 0);
  const pU0 = iso(ox, oy, a, U, 0);
  const pUV = iso(ox, oy, a, U, V);
  const p0V = iso(ox, oy, a, 0, V);
  const b0V: [number, number] = [p0V[0], p0V[1] + thick];
  const bUV: [number, number] = [pUV[0], pUV[1] + thick];
  const bU0: [number, number] = [pU0[0], pU0[1] + thick];

  svgEl(
    "polygon",
    {
      class: "slab-bevel-l",
      points: pts([p0V, pUV, bUV, b0V]),
      fill: leftFill,
      stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );
  svgEl(
    "polygon",
    {
      class: "slab-bevel-r",
      points: pts([pU0, pUV, bUV, bU0]),
      fill: rightFill,
      stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );
  svgEl(
    "polygon",
    {
      class: "slab-top",
      points: pts([p00, pU0, pUV, p0V]),
      fill: topFill,
      stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );

  const step = opts.gridStep ?? 1;
  if (step > 0) {
    const gColor = opts.gridColor ?? INK.grid;
    const dParts: string[] = [];
    for (let u = step; u < U; u += step) {
      const a0 = iso(ox, oy, a, u, 0),
        a1 = iso(ox, oy, a, u, V);
      dParts.push(
        "M" +
          a0[0].toFixed(1) +
          "," +
          a0[1].toFixed(1) +
          "L" +
          a1[0].toFixed(1) +
          "," +
          a1[1].toFixed(1)
      );
    }
    for (let v = step; v < V; v += step) {
      const b0 = iso(ox, oy, a, 0, v),
        b1 = iso(ox, oy, a, U, v);
      dParts.push(
        "M" +
          b0[0].toFixed(1) +
          "," +
          b0[1].toFixed(1) +
          "L" +
          b1[0].toFixed(1) +
          "," +
          b1[1].toFixed(1)
      );
    }
    if (dParts.length)
      svgEl(
        "path",
        { d: dParts.join(""), fill: "none", stroke: gColor, "stroke-width": 0.7 },
        parent
      );
  }
  return { p00, pU0, pUV, p0V, bUV };
}

function drawIsoBlock(
  parent: Element,
  ox: number,
  oy: number,
  a: number,
  u0: number,
  v0: number,
  du: number,
  dv: number,
  h: number,
  colors: { top: string; left: string; right: string; stroke: string },
  sw = 1
) {
  const bU0 = iso(ox, oy, a, u0 + du, v0, 0);
  const bUV = iso(ox, oy, a, u0 + du, v0 + dv, 0);
  const b0V = iso(ox, oy, a, u0, v0 + dv, 0);
  const t00 = iso(ox, oy, a, u0, v0, h);
  const tU0 = iso(ox, oy, a, u0 + du, v0, h);
  const tUV = iso(ox, oy, a, u0 + du, v0 + dv, h);
  const t0V = iso(ox, oy, a, u0, v0 + dv, h);

  svgEl(
    "polygon",
    {
      class: "blk-left",
      points: pts([t0V, tUV, bUV, b0V]),
      fill: colors.left,
      stroke: colors.stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );
  svgEl(
    "polygon",
    {
      class: "blk-right",
      points: pts([tU0, tUV, bUV, bU0]),
      fill: colors.right,
      stroke: colors.stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );
  svgEl(
    "polygon",
    {
      class: "blk-top",
      points: pts([t00, tU0, tUV, t0V]),
      fill: colors.top,
      stroke: colors.stroke,
      "stroke-width": sw,
      "stroke-linejoin": "round",
    },
    parent
  );

  return {
    centerTop: iso(ox, oy, a, u0 + du / 2, v0 + dv / 2, h),
    centerBase: iso(ox, oy, a, u0 + du / 2, v0 + dv / 2, 0),
  };
}

function isBlueLeafKind(kind: string): boolean {
  return (
    kind === "go-package" ||
    kind === "go-files" ||
    kind === "go-test-package" ||
    kind === "crate" ||
    kind === "registry-crate" ||
    kind === "module"
  );
}

function rootPartIds(model: ViewModel): string[] {
  return (model.nodes[ROOT]?.children ?? []).filter(
    (id) => id !== NOT_PLACED_YET && model.nodes[id]
  );
}

export function computeStackCounts(ctx: StackContext): StackLevelCounts {
  const M = ctx.model;
  const topIds = rootPartIds(M);
  const parts = topIds.length;
  let pieces = 0,
    depth2Internal = 0,
    depth2Outside = 0,
    depth2Other = 0;
  let leaves = 0,
    blueLeaves = 0,
    whiteLeaves = 0;
  const leafKinds = new Map<string, number>();

  const walk = (id: string, depth: number) => {
    const n = M.nodes[id];
    if (!n) return;
    if (depth === 2) {
      pieces++;
      if (ctx.outsideKinds.includes(n.kind)) depth2Outside++;
      else if (n.division) depth2Internal++;
      else depth2Other++;
    }
    if (depth >= 3) {
      leaves++;
      leafKinds.set(n.kind, (leafKinds.get(n.kind) ?? 0) + 1);
      if (isBlueLeafKind(n.kind)) blueLeaves++;
      else whiteLeaves++;
    }
    for (const c of n.children) walk(c, depth + 1);
  };
  walk(ROOT, 0);

  let primaryPartId = ROOT;
  let bestScore = -1;
  for (const id of topIds) {
    const n = M.nodes[id];
    if (!n || !n.division || !n.children.length) continue;
    const hasGrid = ctx.viewGrid?.[id] ? 1 : 0;
    const score = hasGrid * 1_000_000 + n.children.length * 100 + leafCount(M, id);
    if (score > bestScore) {
      bestScore = score;
      primaryPartId = id;
    }
  }
  const primaryPartName =
    primaryPartId === ROOT ? "Top view" : (M.nodes[primaryPartId]?.name ?? primaryPartId);

  const goN =
    (leafKinds.get("go-package") ?? 0) +
    (leafKinds.get("go-files") ?? 0) +
    (leafKinds.get("go-test-package") ?? 0);
  const tsN = leafKinds.get("ts-folder") ?? 0;
  const crateN = (leafKinds.get("crate") ?? 0) + (leafKinds.get("registry-crate") ?? 0);
  const modN = leafKinds.get("module") ?? 0;
  let leafSummary = "";
  let leafColorKey = "";
  let blueLegend = "Code unit (Slab 03)";
  if (goN > 0 || tsN > 0) {
    leafSummary = [goN ? goN + " Go packages" : "", tsN ? tsN + " TypeScript folders" : ""]
      .filter(Boolean)
      .join(" · ");
    leafColorKey = "BLUE: GO · WHITE: TYPESCRIPT";
    blueLegend = "Go package (Slab 03)";
  } else if (crateN > 0 || modN > 0) {
    const otherN = Math.max(0, leaves - crateN - modN);
    leafSummary = [
      crateN ? crateN + " Rust crates" : "",
      modN ? modN + " modules" : "",
      otherN ? otherN + " C files & machine resources" : "",
    ]
      .filter(Boolean)
      .join(" · ");
    leafColorKey = "BLUE: RUST CRATES & MODULES · WHITE: C & MACHINE";
    blueLegend = "Rust crate / module (Slab 03)";
  } else {
    leafSummary = leaves + " items";
    leafColorKey = "GROUPED UNDER EACH PART";
  }

  const level2Raw = M.levels[1] ?? "Piece";
  const level3Raw = M.levels[2] ?? "Code or resource";
  const level2Title =
    level2Raw.toUpperCase() === "PIECE" ? "PARTS & PIECES" : level2Raw.toUpperCase();
  const level3Title =
    level3Raw.toUpperCase() === "PACKAGE OR FOLDER"
      ? "PACKAGES & FOLDERS"
      : level3Raw.toUpperCase().replace(" OR ", " & ") + (level3Raw.endsWith("s") ? "" : "S");

  return {
    parts,
    pieces,
    depth2Internal,
    depth2Outside,
    depth2Other,
    leaves,
    blueLeaves,
    whiteLeaves,
    leafSummary,
    leafColorKey,
    blueLegend,
    primaryPartId,
    primaryPartName,
    connections: M.lines.length,
    sourceFiles: ctx.sourceFileCount,
    level2Title,
    level3Title,
  };
}

function isOutsidePart(ctx: StackContext, id: string): boolean {
  const n = ctx.model.nodes[id];
  if (!n) return false;
  if (ctx.outsideKinds.includes(n.kind)) return true;
  return (
    n.children.length > 0 &&
    n.children.every((c) => ctx.outsideKinds.includes(ctx.model.nodes[c]?.kind ?? ""))
  );
}

function leafCount(M: ViewModel, id: string): number {
  const n = M.nodes[id];
  if (!n) return 0;
  if (!n.children.length) return 1;
  return n.children.reduce((s, c) => s + leafCount(M, c), 0);
}

export interface BoxFootprint {
  u: number;
  v: number;
  du: number;
  dv: number;
}

function getBandSlots(nOwn: number, nOut: number): { front: BoxFootprint[]; back: BoxFootprint[] } {
  const allFront7: BoxFootprint[] = [
    { u: 1.2, v: 15.2, du: 2.5, dv: 1.7 },
    { u: 5.5, v: 15.2, du: 2.5, dv: 1.7 },
    { u: 9.8, v: 15.2, du: 2.5, dv: 1.7 },
    { u: 14.5, v: 14.5, du: 2.9, dv: 2.1 },
    { u: 15.2, v: 9.8, du: 2.2, dv: 2.0 },
    { u: 15.2, v: 5.5, du: 2.2, dv: 2.0 },
    { u: 15.2, v: 1.2, du: 2.2, dv: 2.0 },
  ];
  let front: BoxFootprint[];
  if (nOwn <= 4) {
    front = [allFront7[1], allFront7[2], allFront7[3], allFront7[4]];
  } else if (nOwn === 5) {
    front = [allFront7[1], allFront7[2], allFront7[3], allFront7[4], allFront7[5]];
  } else if (nOwn === 6) {
    front = [allFront7[0], allFront7[1], allFront7[2], allFront7[3], allFront7[4], allFront7[5]];
  } else {
    front = [...allFront7];
    for (let k = 7; k < nOwn; k++) {
      front.push({ u: 1.5 + ((k - 7) % 3) * 4.0, v: 11.4, du: 2.4, dv: 1.6 });
    }
  }

  const outCols = nOut <= 4 ? 2 : 3;
  const outRows = Math.max(1, Math.ceil(nOut / outCols));
  const back: BoxFootprint[] = [];
  const areaU0 = nOut <= 4 ? 2.4 : 1.4,
    areaU1 = nOut <= 4 ? 11.6 : 12.0;
  const areaV0 = 1.6,
    areaV1 = nOut <= 4 ? 10.6 : 10.2;
  const du = 2.5,
    dv = 1.6;
  const stepU = outCols > 1 ? (areaU1 - areaU0 - du) / (outCols - 1) : 0;
  const stepV = outRows > 1 ? (areaV1 - areaV0 - dv) / (outRows - 1) : 0;
  for (let i = 0; i < nOut; i++) {
    const r = Math.floor(i / outCols),
      c = i % outCols;
    back.push({ u: areaU0 + c * stepU, v: areaV0 + r * stepV, du, dv });
  }
  return { front, back };
}

function segCross2D(
  ax: number,
  ay: number,
  bx: number,
  by: number,
  cx: number,
  cy: number,
  dx: number,
  dy: number
): boolean {
  const ccw = (p1x: number, p1y: number, p2x: number, p2y: number, p3x: number, p3y: number) =>
    (p3y - p1y) * (p2x - p1x) > (p2y - p1y) * (p3x - p1x);
  return (
    ccw(ax, ay, cx, cy, dx, dy) !== ccw(bx, by, cx, cy, dx, dy) &&
    ccw(ax, ay, bx, by, cx, cy) !== ccw(ax, ay, bx, by, dx, dy)
  );
}

function measureRoutedScore(
  routes: Map<string, [number, number][]>,
  blocks: Map<string, BoxFootprint>,
  edges: StackEdge[]
) {
  const segs: {
    ei: number;
    x1: number;
    y1: number;
    x2: number;
    y2: number;
    horiz: boolean;
    vert: boolean;
  }[] = [];
  let totalLen = 0;
  edges.forEach((e, ei) => {
    const pts = routes.get(e.key ?? e.from + "⇄" + e.to);
    if (!pts) return;
    for (let i = 1; i < pts.length; i++) {
      const [x1, y1] = pts[i - 1],
        [x2, y2] = pts[i];
      const len = Math.hypot(x2 - x1, y2 - y1);
      totalLen += len;
      if (len > 0.01)
        segs.push({
          ei,
          x1,
          y1,
          x2,
          y2,
          horiz: Math.abs(y1 - y2) < 0.02,
          vert: Math.abs(x1 - x2) < 0.02,
        });
    }
  });
  let crossings = 0,
    longestShared = 0;
  for (let i = 0; i < segs.length; i++) {
    const a = segs[i];
    for (let j = i + 1; j < segs.length; j++) {
      const b = segs[j];
      if (a.ei === b.ei) continue;
      if (a.horiz && b.vert) {
        const ax0 = Math.min(a.x1, a.x2),
          ax1 = Math.max(a.x1, a.x2);
        const by0 = Math.min(b.y1, b.y2),
          by1 = Math.max(b.y1, b.y2);
        if (b.x1 > ax0 + 0.05 && b.x1 < ax1 - 0.05 && a.y1 > by0 + 0.05 && a.y1 < by1 - 0.05)
          crossings++;
      } else if (a.vert && b.horiz) {
        const bx0 = Math.min(b.x1, b.x2),
          bx1 = Math.max(b.x1, b.x2);
        const ay0 = Math.min(a.y1, a.y2),
          ay1 = Math.max(a.y1, a.y2);
        if (a.x1 > bx0 + 0.05 && a.x1 < bx1 - 0.05 && b.y1 > ay0 + 0.05 && b.y1 < ay1 - 0.05)
          crossings++;
      } else if (a.horiz && b.horiz && Math.abs(a.y1 - b.y1) < 0.05) {
        const ov =
          Math.min(Math.max(a.x1, a.x2), Math.max(b.x1, b.x2)) -
          Math.max(Math.min(a.x1, a.x2), Math.min(b.x1, b.x2));
        if (ov > longestShared) longestShared = ov;
      } else if (a.vert && b.vert && Math.abs(a.x1 - b.x1) < 0.05) {
        const ov =
          Math.min(Math.max(a.y1, a.y2), Math.max(b.y1, b.y2)) -
          Math.max(Math.min(a.y1, a.y2), Math.min(b.y1, b.y2));
        if (ov > longestShared) longestShared = ov;
      }
    }
  }
  return {
    crossings,
    totalLen,
    longestShared,
    score: crossings * 120 + longestShared * 50 + totalLen,
  };
}

function routeSlabEdges(
  blocks: Map<string, BoxFootprint>,
  edges: StackEdge[],
  U: number,
  V: number
): Map<string, [number, number][]> {
  const step = 0.5;
  const NU = Math.round(U / step) + 1;
  const NV = Math.round(V / step) + 1;
  const idxOf = (iu: number, iv: number) => iv * NU + iu;
  const cellUsed = new Uint8Array(NU * NV);
  const segUsed = new Set<string>();
  const out = new Map<string, [number, number][]>();

  const sidePortCount = new Map<string, number>();
  const pickPort = (
    id: string,
    box: BoxFootprint,
    toward: BoxFootprint
  ): { edgePt: [number, number]; gridPt: [number, number] } => {
    const cu = box.u + box.du / 2,
      cv = box.v + box.dv / 2;
    const tu = toward.u + toward.du / 2,
      tv = toward.v + toward.dv / 2;
    const du = tu - cu,
      dv = tv - cv;
    const mag = Math.hypot(du, dv) || 1;
    const nx = du / mag,
      ny = dv / mag;

    const candidates: Array<{ side: "N" | "S" | "E" | "W"; dot: number }> = [
      { side: "E", dot: nx },
      { side: "W", dot: -nx },
      { side: "S", dot: ny },
      { side: "N", dot: -ny },
    ];
    let bestSide: "N" | "S" | "E" | "W" = "N";
    let bestScore = -1e9;
    for (const c of candidates) {
      const cnt = sidePortCount.get(id + ":" + c.side) ?? 0;
      const sc = c.dot - cnt * 0.48;
      if (sc > bestScore) {
        bestScore = sc;
        bestSide = c.side;
      }
    }
    const sk = id + ":" + bestSide;
    const n = sidePortCount.get(sk) ?? 0;
    sidePortCount.set(sk, n + 1);
    const slot = n === 0 ? 0 : (n % 2 === 1 ? 1 : -1) * Math.ceil(n / 2);

    if (bestSide === "E" || bestSide === "W") {
      const eu = bestSide === "E" ? box.u + box.du : box.u;
      const ev = Math.max(box.v + 0.15, Math.min(box.v + box.dv - 0.15, cv + slot * 0.52));
      const gu = Math.max(
        0,
        Math.min(
          NU - 1,
          bestSide === "E" ? Math.ceil((eu + 0.25) / step) : Math.floor((eu - 0.25) / step)
        )
      );
      const gv = Math.max(0, Math.min(NV - 1, Math.round(ev / step)));
      return { edgePt: [eu, ev], gridPt: [gu, gv] };
    } else {
      const ev = bestSide === "S" ? box.v + box.dv : box.v;
      const eu = Math.max(box.u + 0.15, Math.min(box.u + box.du - 0.15, cu + slot * 0.55));
      const gu = Math.max(0, Math.min(NU - 1, Math.round(eu / step)));
      const gv = Math.max(
        0,
        Math.min(
          NV - 1,
          bestSide === "S" ? Math.ceil((ev + 0.25) / step) : Math.floor((ev - 0.25) / step)
        )
      );
      return { edgePt: [eu, ev], gridPt: [gu, gv] };
    }
  };

  const orderedEdges = [...edges].sort((ea, eb) => {
    const fa = blocks.get(ea.from),
      ta = blocks.get(ea.to);
    const fb = blocks.get(eb.from),
      tb = blocks.get(eb.to);
    const da =
      fa && ta
        ? Math.abs(fa.u + fa.du / 2 - (ta.u + ta.du / 2)) +
          Math.abs(fa.v + fa.dv / 2 - (ta.v + ta.dv / 2))
        : 0;
    const db =
      fb && tb
        ? Math.abs(fb.u + fb.du / 2 - (tb.u + tb.du / 2)) +
          Math.abs(fb.v + fb.dv / 2 - (tb.v + tb.dv / 2))
        : 0;
    return da - db;
  });

  const dirs: [number, number][] = [
    [1, 0],
    [-1, 0],
    [0, 1],
    [0, -1],
  ];

  for (const edge of orderedEdges) {
    const fa = blocks.get(edge.from),
      fb = blocks.get(edge.to);
    if (!fa || !fb) continue;
    const key = edge.key ?? edge.from + "⇄" + edge.to;
    const pA = pickPort(edge.from, fa, fb);
    const pB = pickPort(edge.to, fb, fa);

    const blocked = new Uint8Array(NU * NV);
    for (const [bid, b] of blocks) {
      const isEnd = bid === edge.from || bid === edge.to;
      const pad = isEnd ? -0.15 : 0.35;
      const u0 = Math.max(0, Math.floor((b.u - pad) / step));
      const u1 = Math.min(NU - 1, Math.ceil((b.u + b.du + pad) / step));
      const v0 = Math.max(0, Math.floor((b.v - pad) / step));
      const v1 = Math.min(NV - 1, Math.ceil((b.v + b.dv + pad) / step));
      for (let iv = v0; iv <= v1; iv++) {
        for (let iu = u0; iu <= u1; iu++) blocked[idxOf(iu, iv)] = 1;
      }
    }

    const hasOpenNeighbor = (iu: number, iv: number) =>
      dirs.some(([du0, dv0]) => {
        const nu = iu + du0,
          nv = iv + dv0;
        return nu >= 0 && nu < NU && nv >= 0 && nv < NV && !blocked[idxOf(nu, nv)];
      });
    const nearestOpen = (g: [number, number]): [number, number] => {
      if (!blocked[idxOf(g[0], g[1])] && hasOpenNeighbor(g[0], g[1])) return g;
      for (let rad = 1; rad <= 6; rad++) {
        for (let dv0 = -rad; dv0 <= rad; dv0++) {
          for (let du0 = -rad; du0 <= rad; du0++) {
            const nu = g[0] + du0,
              nv = g[1] + dv0;
            if (
              nu >= 0 &&
              nu < NU &&
              nv >= 0 &&
              nv < NV &&
              !blocked[idxOf(nu, nv)] &&
              hasOpenNeighbor(nu, nv)
            )
              return [nu, nv];
          }
        }
      }
      return g;
    };
    const gA = nearestOpen(pA.gridPt),
      gB = nearestOpen(pB.gridPt);
    const sIdx = idxOf(gA[0], gA[1]);
    const tIdx = idxOf(gB[0], gB[1]);
    blocked[sIdx] = 0;
    blocked[tIdx] = 0;

    const totalStates = NU * NV * 4;
    const dist = new Float64Array(totalStates).fill(1e9);
    const prev = new Int32Array(totalStates).fill(-1);
    const heapS: number[] = [];
    const heapC: number[] = [];
    const push = (st: number, cost: number) => {
      heapS.push(st);
      heapC.push(cost);
      let i = heapS.length - 1;
      while (i > 0) {
        const p = (i - 1) >> 1;
        if (heapC[p] <= heapC[i]) break;
        [heapS[p], heapS[i]] = [heapS[i], heapS[p]];
        [heapC[p], heapC[i]] = [heapC[i], heapC[p]];
        i = p;
      }
    };
    const pop = (): [number, number] => {
      const s0 = heapS[0],
        c0 = heapC[0];
      const sl = heapS.pop()!,
        cl = heapC.pop()!;
      if (heapS.length) {
        heapS[0] = sl;
        heapC[0] = cl;
        let i = 0;
        while (true) {
          const l = 2 * i + 1,
            r = l + 1;
          let m = i;
          if (l < heapS.length && heapC[l] < heapC[m]) m = l;
          if (r < heapS.length && heapC[r] < heapC[m]) m = r;
          if (m === i) break;
          [heapS[m], heapS[i]] = [heapS[i], heapS[m]];
          [heapC[m], heapC[i]] = [heapC[i], heapC[m]];
          i = m;
        }
      }
      return [s0, c0];
    };

    for (let d = 0; d < 4; d++) {
      const st = sIdx * 4 + d;
      dist[st] = 0;
      push(st, 0);
    }
    let bestGoal = -1;
    while (heapS.length) {
      const [st, cost] = pop();
      if (cost > dist[st]) continue;
      const cell = st >> 2,
        dir = st & 3;
      if (cell === tIdx) {
        bestGoal = st;
        break;
      }
      const iu = cell % NU,
        iv = (cell - iu) / NU;
      for (let nd = 0; nd < 4; nd++) {
        const nu = iu + dirs[nd][0],
          nv = iv + dirs[nd][1];
        if (nu < 0 || nu >= NU || nv < 0 || nv >= NV) continue;
        const nc = idxOf(nu, nv);
        if (blocked[nc]) continue;
        const sk = cell < nc ? cell + ":" + nc : nc + ":" + cell;
        const sharedPen = segUsed.has(sk) ? 40 : 0;
        const crossPen = cellUsed[nc] * 5.5;
        const nst = nc * 4 + nd;
        const ncost = cost + 1 + (nd !== dir ? 1.5 : 0) + sharedPen + crossPen;
        if (ncost < dist[nst]) {
          dist[nst] = ncost;
          prev[nst] = st;
          push(nst, ncost);
        }
      }
    }

    const rawPts: [number, number][] = [];
    if (bestGoal >= 0) {
      let cur = bestGoal;
      let prevCell = -1;
      while (cur >= 0) {
        const cell = cur >> 2;
        const iu = cell % NU,
          iv = (cell - iu) / NU;
        cellUsed[cell]++;
        if (prevCell >= 0) {
          const sk = cell < prevCell ? cell + ":" + prevCell : prevCell + ":" + cell;
          segUsed.add(sk);
        }
        prevCell = cell;
        rawPts.push([iu * step, iv * step]);
        cur = prev[cur];
      }
      rawPts.reverse();
    } else {
      rawPts.push([gA[0] * step, gA[1] * step], [gB[0] * step, gB[1] * step]);
    }

    const full: [number, number][] = [pA.edgePt];
    if (rawPts.length) {
      const f = rawPts[0];
      if (Math.abs(pA.edgePt[0] - f[0]) > 0.01 && Math.abs(pA.edgePt[1] - f[1]) > 0.01)
        full.push([pA.edgePt[0], f[1]]);
    }
    for (const pt of rawPts) full.push(pt);
    if (rawPts.length) {
      const l = rawPts[rawPts.length - 1];
      if (Math.abs(pB.edgePt[0] - l[0]) > 0.01 && Math.abs(pB.edgePt[1] - l[1]) > 0.01)
        full.push([l[0], pB.edgePt[1]]);
    }
    full.push(pB.edgePt);

    const simp: [number, number][] = [];
    for (const pt of full) {
      if (simp.length >= 2) {
        const a0 = simp[simp.length - 2],
          b0 = simp[simp.length - 1];
        const sameU = Math.abs(a0[0] - b0[0]) < 0.01 && Math.abs(b0[0] - pt[0]) < 0.01;
        const sameV = Math.abs(a0[1] - b0[1]) < 0.01 && Math.abs(b0[1] - pt[1]) < 0.01;
        if (sameU || sameV) {
          simp[simp.length - 1] = pt;
          continue;
        }
      }
      if (
        !simp.length ||
        Math.hypot(simp[simp.length - 1][0] - pt[0], simp[simp.length - 1][1] - pt[1]) > 0.01
      )
        simp.push(pt);
    }
    out.set(key, simp);
  }
  return out;
}

function freePartFootprint(
  occupied: BoxFootprint[],
  U: number,
  V: number
): BoxFootprint | undefined {
  const du = 2.5,
    dv = 1.7,
    gap = 1;
  const us = [gap, ...occupied.map((box) => box.u + box.du + gap)].sort((a, b) => a - b);
  const vs = [gap, ...occupied.map((box) => box.v + box.dv + gap)].sort((a, b) => a - b);
  for (const v of vs) {
    if (v + dv > V - gap) break;
    for (const u of us) {
      if (u + du > U - gap) break;
      if (
        occupied.every(
          (box) =>
            u + du + gap <= box.u ||
            box.u + box.du + gap <= u ||
            v + dv + gap <= box.v ||
            box.v + box.dv + gap <= v
        )
      )
        return { u, v, du, dv };
    }
  }
}

function placeFixedParts(
  slots: NonNullable<PageWords["stackSlots"]>,
  model: ViewModel,
  topIds: string[],
  U: number,
  V: number
) {
  const coords = new Map<string, BoxFootprint>();
  const byName = new Map<string, string>();
  for (const id of topIds) {
    const name = model.nodes[id].name;
    if (!byName.has(name)) byName.set(name, id);
  }
  for (const [name, box] of Object.entries(slots)) {
    const id = byName.get(name);
    if (id !== undefined) coords.set(id, box);
  }
  const occupied = Object.values(slots);
  for (const id of topIds.filter((id) => !coords.has(id)).sort()) {
    const box = freePartFootprint(occupied, U, V);
    if (!box) break;
    coords.set(id, box);
    occupied.push(box);
  }
  return coords;
}

const layoutSearchCache = new WeakMap<
  ViewModel,
  { coords: Map<string, BoxFootprint>; routes: Map<string, [number, number][]> }
>();

function computeStackLayout(
  ctx: StackContext,
  U: number,
  V: number
): { coords: Map<string, BoxFootprint>; routes: Map<string, [number, number][]> } {
  const cached = layoutSearchCache.get(ctx.model);
  if (cached) return cached;

  const M = ctx.model;
  const topIds = rootPartIds(M);
  if (ctx.stackSlots) {
    const coords = placeFixedParts(ctx.stackSlots, M, topIds, U, V);
    const result = { coords, routes: routeSlabEdges(coords, ctx.topEdges, U, V) };
    layoutSearchCache.set(M, result);
    return result;
  }
  const deg = new Map<string, number>();
  for (const e of ctx.topEdges) {
    if (e.from === NOT_PLACED_YET || e.to === NOT_PLACED_YET) continue;
    deg.set(e.from, (deg.get(e.from) ?? 0) + 1);
    deg.set(e.to, (deg.get(e.to) ?? 0) + 1);
  }
  const ownBase = topIds
    .filter((id) => !isOutsidePart(ctx, id))
    .sort((a, b) => (deg.get(b) ?? 0) - (deg.get(a) ?? 0) || a.localeCompare(b));
  const outBase = topIds
    .filter((id) => isOutsidePart(ctx, id))
    .sort((a, b) => (deg.get(b) ?? 0) - (deg.get(a) ?? 0) || a.localeCompare(b));
  const { front, back } = getBandSlots(ownBase.length, outBase.length);

  const buildMap = (ownOrd: string[], outOrd: string[]): Map<string, BoxFootprint> => {
    const m = new Map<string, BoxFootprint>();
    ownOrd.forEach((id, i) => {
      m.set(id, front[i]);
    });
    outOrd.forEach((id, i) => {
      m.set(id, back[i]);
    });
    return m;
  };

  const cheapScore = (ownOrd: string[], outOrd: string[]): number => {
    const m = buildMap(ownOrd, outOrd);
    const segs: [number, number, number, number, string, string][] = [];
    let len = 0;
    for (const e of ctx.topEdges) {
      const fa = m.get(e.from),
        fb = m.get(e.to);
      if (!fa || !fb) continue;
      const ax = fa.u + fa.du / 2,
        ay = fa.v + fa.dv / 2;
      const bx = fb.u + fb.du / 2,
        by = fb.v + fb.dv / 2;
      len += Math.abs(ax - bx) + Math.abs(ay - by);
      segs.push([ax, ay, bx, by, e.from, e.to]);
    }
    let cross = 0;
    for (let i = 0; i < segs.length; i++) {
      const a = segs[i];
      for (let j = i + 1; j < segs.length; j++) {
        const b = segs[j];
        if (a[4] === b[4] || a[4] === b[5] || a[5] === b[4] || a[5] === b[5]) continue;
        if (segCross2D(a[0], a[1], a[2], a[3], b[0], b[1], b[2], b[3])) cross++;
      }
    }
    return cross * 100 + len;
  };

  const rotate = <T>(arr: T[], k: number) =>
    arr.length ? [...arr.slice(k % arr.length), ...arr.slice(0, k % arr.length)] : [];
  const seeds: Array<[string[], string[]]> = [];
  for (let r = 0; r < Math.max(1, ownBase.length); r++) {
    seeds.push([rotate(ownBase, r), rotate(outBase, r)]);
    seeds.push([[...rotate(ownBase, r)].reverse(), rotate(outBase, r + 1)]);
    seeds.push([rotate(ownBase, r), [...rotate(outBase, r)].reverse()]);
  }

  const seenKeys = new Set<string>();
  const finalists: Array<{ ownOrd: string[]; outOrd: string[]; score: number }> = [];

  for (const [sOwn, sOut] of seeds) {
    const curOwn = [...sOwn],
      curOut = [...sOut];
    let curScore = cheapScore(curOwn, curOut);
    let improved = true;
    while (improved) {
      improved = false;
      for (let i = 0; i < curOwn.length; i++) {
        for (let j = i + 1; j < curOwn.length; j++) {
          [curOwn[i], curOwn[j]] = [curOwn[j], curOwn[i]];
          const sc = cheapScore(curOwn, curOut);
          if (sc < curScore - 1e-6) {
            curScore = sc;
            improved = true;
          } else [curOwn[i], curOwn[j]] = [curOwn[j], curOwn[i]];
        }
      }
      for (let i = 0; i < curOut.length; i++) {
        for (let j = i + 1; j < curOut.length; j++) {
          [curOut[i], curOut[j]] = [curOut[j], curOut[i]];
          const sc = cheapScore(curOwn, curOut);
          if (sc < curScore - 1e-6) {
            curScore = sc;
            improved = true;
          } else [curOut[i], curOut[j]] = [curOut[j], curOut[i]];
        }
      }
    }
    const sig = curOwn.join(",") + "|" + curOut.join(",");
    if (!seenKeys.has(sig)) {
      seenKeys.add(sig);
      finalists.push({ ownOrd: curOwn, outOrd: curOut, score: curScore });
    }
  }

  finalists.sort((a, b) => a.score - b.score);
  const topCandidates = finalists.slice(0, 16);

  let bestCoords = buildMap(ownBase, outBase);
  let bestRoutes = routeSlabEdges(bestCoords, ctx.topEdges, U, V);
  let bestScore = measureRoutedScore(bestRoutes, bestCoords, ctx.topEdges).score;

  for (const cand of topCandidates) {
    const coords = buildMap(cand.ownOrd, cand.outOrd);
    const routes = routeSlabEdges(coords, ctx.topEdges, U, V);
    const m = measureRoutedScore(routes, coords, ctx.topEdges);
    if (m.score < bestScore) {
      bestScore = m.score;
      bestCoords = coords;
      bestRoutes = routes;
    }
  }

  const result = { coords: bestCoords, routes: bestRoutes };
  layoutSearchCache.set(ctx.model, result);
  return result;
}

function computePartFootprints(ctx: StackContext, U: number, V: number): Map<string, BoxFootprint> {
  return computeStackLayout(ctx, U, V).coords;
}

function floorRoutePts(
  ox: number,
  oy: number,
  a: number,
  fa: BoxFootprint,
  fb: BoxFootprint,
  laneOffset: number
): [number, number][] {
  const au = fa.u + fa.du / 2,
    av = fa.v + fa.dv / 2;
  const bu = fb.u + fb.du / 2,
    bv = fb.v + fb.dv / 2;
  const du = bu - au,
    dv = bv - av;
  if (Math.abs(du) >= Math.abs(dv)) {
    const su = du > 0 ? fa.u + fa.du + 0.03 : fa.u - 0.03,
      sv = av + laneOffset;
    const eu = du > 0 ? fb.u - 0.04 : fb.u + fb.du + 0.04,
      ev = bv + laneOffset;
    const mu = (su + eu) / 2 + laneOffset * 0.5;
    return [
      iso(ox, oy, a, su, sv),
      iso(ox, oy, a, mu, sv),
      iso(ox, oy, a, mu, ev),
      iso(ox, oy, a, eu, ev),
    ];
  } else {
    const sv = dv > 0 ? fa.v + fa.dv + 0.03 : fa.v - 0.03,
      su = au + laneOffset;
    const ev = dv > 0 ? fb.v - 0.04 : fb.v + fb.dv + 0.04,
      eu = bu + laneOffset;
    const mv = (sv + ev) / 2 + laneOffset * 0.5;
    return [
      iso(ox, oy, a, su, sv),
      iso(ox, oy, a, su, mv),
      iso(ox, oy, a, eu, mv),
      iso(ox, oy, a, eu, ev),
    ];
  }
}

function shortBlockLines(name: string): string[] {
  const words = name.split(/\s+/);
  if (words.length <= 1 || name.length <= 13) return [name];
  let bestIdx = 1,
    bestDiff = Infinity;
  for (let i = 1; i < words.length; i++) {
    const l1 = words.slice(0, i).join(" "),
      l2 = words.slice(i).join(" ");
    const diff = Math.abs(l1.length - l2.length);
    if (diff < bestDiff) {
      bestDiff = diff;
      bestIdx = i;
    }
  }
  return [words.slice(0, bestIdx).join(" "), words.slice(bestIdx).join(" ")];
}

interface PlacedPart {
  id: string;
  node: ViewNode;
  outside: boolean;
  box: BoxFootprint;
  centerTop: [number, number];
  centerBase: [number, number];
  el: SVGGElement;
}

interface PlacedPiece {
  id: string;
  partId: string;
  node: ViewNode;
  outside: boolean;
  box: BoxFootprint;
  centerTop: [number, number];
  el: SVGGElement;
}

export function renderFullStack(
  container: HTMLElement,
  ctx: StackContext,
  cb: StackCallbacks
): { focusPart: (partId: string | null) => void } {
  const M = ctx.model;
  const counts = computeStackCounts(ctx);
  container.replaceChildren();

  const wrap = document.createElement("div");
  wrap.className = "stack-hero";

  const header = document.createElement("div");
  header.className = "stack-hero__head";
  const levelCount = 2 + (counts.leaves > 0 ? 1 : 0) + (counts.sourceFiles > 0 ? 1 : 0);
  header.innerHTML =
    '<div class="stack-hero__eyebrow"><span class="stack-chip">' +
    levelCount +
    ' LEVELS</span><span class="stack-hero__meta">' +
    escHtml(
      [
        counts.parts + " PARTS",
        counts.pieces + " PIECES",
        counts.leaves ? counts.leaves + " " + counts.level3Title : "",
        counts.sourceFiles ? counts.sourceFiles.toLocaleString() + " FILES" : "",
      ]
        .filter(Boolean)
        .join(" · ")
    ) +
    '</span></div><p class="stack-hero__lead">Hover any block to trace its lines and code straight down the stack. Click a slab or block to turn it flat.</p>';
  wrap.appendChild(header);

  const svgWrap = document.createElement("div");
  svgWrap.className = "stack-hero__svgwrap";

  const U = 20,
    V = 20;
  const a = 19.8;
  const ox = 385;
  const slabYs = [14, 186, 336, 470];
  const thicks = [13, 10, 10, 11];
  const labelX = 768;

  const minX = ox - V * a * COS - 16;
  const maxX = labelX + 340;
  const minY = slabYs[0] - 16;
  const hasSlab3 = counts.sourceFiles > 0;
  const lastSlabY = hasSlab3 ? slabYs[3] : slabYs[2];
  const maxY = lastSlabY + (U + V) * a * SIN + thicks[3] + 18;
  const vbW = maxX - minX,
    vbH = maxY - minY;

  const svg = svgEl(
    "svg",
    {
      class: "stack-svg",
      viewBox:
        minX.toFixed(0) + " " + minY.toFixed(0) + " " + vbW.toFixed(0) + " " + vbH.toFixed(0),
      preserveAspectRatio: "xMidYMid meet",
      role: "img",
      "aria-label": ctx.systemName + " 3D architecture stack with 4 levels",
    },
    svgWrap
  );
  addArrowMarkers(svg, "stk");

  const gSlab3 = svgEl(
    "g",
    {
      class: "iso-slab iso-slab--3",
      "data-level": "3",
      tabindex: "0",
      role: "button",
      "aria-label": "Level 4: Source code",
    },
    svg
  );
  const gSlab2 = svgEl(
    "g",
    {
      class: "iso-slab iso-slab--2",
      "data-level": "2",
      tabindex: "0",
      role: "button",
      "aria-label": "Level 3: Packages and folders",
    },
    svg
  );
  const gSlab1 = svgEl(
    "g",
    {
      class: "iso-slab iso-slab--1",
      "data-level": "1",
      tabindex: "0",
      role: "button",
      "aria-label": "Level 2: Parts and pieces",
    },
    svg
  );
  const gBeams = svgEl("g", { class: "iso-beams", "aria-hidden": "true" }, svg);
  const gSlab0 = svgEl(
    "g",
    {
      class: "iso-slab iso-slab--0",
      "data-level": "0",
      tabindex: "0",
      role: "button",
      "aria-label": "Level 1: The whole system",
    },
    svg
  );
  const gLabels = svgEl("g", { class: "iso-labels" }, svg);
  const slabGroups = [gSlab0, gSlab1, gSlab2, gSlab3];

  const topIds = M.nodes[ROOT]?.children ?? [];
  const { coords: partCoords, routes: routedUV } = computeStackLayout(ctx, U, V);
  const orderedParts = topIds
    .filter((id) => partCoords.has(id))
    .sort((aId, bId) => {
      const ca = partCoords.get(aId)!,
        cb = partCoords.get(bId)!;
      return ca.u + ca.v - (cb.u + cb.v);
    });

  const textParts = topIds.filter((id) => M.nodes[id] && !partCoords.has(id));
  const parkedAt = textParts.indexOf(NOT_PLACED_YET);
  if (parkedAt > 0) textParts.unshift(...textParts.splice(parkedAt, 1));
  function roomLinks(ids: string[], style: string, label: string) {
    const nav = document.createElement("nav");
    nav.className = style;
    nav.setAttribute("aria-label", label);
    for (const id of ids) {
      const node = M.nodes[id];
      if (!node) continue;
      const count = node.children.length || (node.division ? 0 : 1);
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = `${node.name} (${count.toLocaleString()} ${count === 1 ? "box" : "boxes"})`;
      button.onclick = () => {
        if (id === NOT_PLACED_YET || (node.division && node.children.length))
          cb.onOpenRoom(id, null);
        else cb.onOpenRoom(ROOT, id);
      };
      nav.appendChild(button);
    }
    return nav;
  }
  if (textParts.length) {
    header
      .querySelector(".stack-hero__eyebrow")!
      .appendChild(roomLinks(textParts, "stack-hero__rooms", "Other boxes"));
  }

  const captureMorph = (levelIdx: number): StackMorphSnapshot => {
    const blockRects = new Map<string, DOMRect>();
    for (const el of svg.querySelectorAll<SVGGElement>(".iso-block[data-id]")) {
      blockRects.set(el.dataset.id!, el.getBoundingClientRect());
    }
    return {
      levelIdx,
      slabRect: slabGroups[levelIdx].getBoundingClientRect(),
      stackRect: svg.getBoundingClientRect(),
      blockRects,
    };
  };

  if (!hasSlab3) gSlab3.setAttribute("display", "none");
  const p3 = drawSlabPlate(gSlab3, ox, slabYs[3], a, U, V, thicks[3], {
    topFill: "#FAFCFE",
    leftFill: INK.ground,
    rightFill: INK.groundDeep,
    gridStep: 2,
    gridColor: "#DCE7F3",
  });
  const fileDotsByPart = new Map<string, SVGGElement>();
  for (const partId of orderedParts) {
    const box = partCoords.get(partId);
    if (!box) continue;
    const leaves = leafCount(M, partId),
      outside = isOutsidePart(ctx, partId);
    const fg = svgEl("g", { class: "file-cluster", "data-part": partId }, gSlab3);
    fileDotsByPart.set(partId, fg);
    const cols = outside ? 3 : Math.min(8, Math.max(4, Math.ceil(Math.sqrt(leaves) * 1.1)));
    const rows = outside ? 2 : Math.min(5, Math.max(3, Math.ceil(Math.sqrt(leaves) * 0.8)));
    const su = box.du / cols,
      sv = box.dv / rows;
    const dTicks: string[] = [];
    for (let r = 0; r < rows; r++) {
      for (let c = 0; c < cols; c++) {
        const u0 = box.u + c * su + su * 0.2,
          v0 = box.v + r * sv + sv * 0.3;
        const pA = iso(ox, slabYs[3], a, u0, v0),
          pB = iso(ox, slabYs[3], a, u0 + su * 0.55, v0);
        dTicks.push(
          "M" +
            pA[0].toFixed(1) +
            "," +
            pA[1].toFixed(1) +
            "L" +
            pB[0].toFixed(1) +
            "," +
            pB[1].toFixed(1)
        );
      }
    }
    svgEl(
      "path",
      {
        class: "file-ticks",
        d: dTicks.join(""),
        fill: "none",
        stroke: outside ? "rgba(87,135,207,0.35)" : "rgba(26,26,26,0.38)",
        "stroke-width": outside ? 0.9 : 1.15,
        "stroke-linecap": "round",
      },
      fg
    );
  }

  const p2 = drawSlabPlate(gSlab2, ox, slabYs[2], a, U, V, thicks[2], {
    topFill: INK.paper,
    leftFill: INK.ground,
    rightFill: INK.groundDeep,
    gridStep: 2,
  });
  const pkgCellsByPart = new Map<string, SVGPolygonElement[]>();
  for (const partId of orderedParts) {
    const box = partCoords.get(partId);
    if (!box) continue;
    const pkgs: { isTs: boolean }[] = [];
    const collectLeaves = (id: string, depth: number) => {
      const n = M.nodes[id];
      if (!n) return;
      if (depth >= 3) {
        pkgs.push({ isTs: !isBlueLeafKind(n.kind) });
        return;
      }
      for (const ch of n.children) collectLeaves(ch, depth + 1);
    };
    collectLeaves(partId, 1);
    if (!pkgs.length) continue;
    const maxShow = Math.min(pkgs.length, 48),
      stride = Math.max(1, pkgs.length / maxShow);
    const gCols = Math.max(2, Math.ceil(Math.sqrt(maxShow * (box.du / box.dv))));
    const gRows = Math.max(2, Math.ceil(maxShow / gCols));
    const su = box.du / gCols,
      sv = box.dv / gRows,
      padU = su * 0.12,
      padV = sv * 0.12;
    const cells: SVGPolygonElement[] = [];
    for (let i = 0; i < maxShow; i++) {
      const item = pkgs[Math.min(pkgs.length - 1, Math.floor(i * stride))];
      const cu = i % gCols,
        cv = Math.floor(i / gCols);
      const u0 = box.u + cu * su + padU,
        v0 = box.v + cv * sv + padV;
      const du = Math.max(0.06, su - padU * 2),
        dv = Math.max(0.06, sv - padV * 2);
      const poly = svgEl(
        "polygon",
        {
          class: "pkg-cell",
          "data-part": partId,
          points: pts([
            iso(ox, slabYs[2], a, u0, v0),
            iso(ox, slabYs[2], a, u0 + du, v0),
            iso(ox, slabYs[2], a, u0 + du, v0 + dv),
            iso(ox, slabYs[2], a, u0, v0 + dv),
          ]),
          fill: item.isTs ? INK.paper : INK.blue75,
          stroke: item.isTs ? "rgba(26,26,26,0.5)" : "rgba(31,95,191,0.65)",
          "stroke-width": 0.55,
        },
        gSlab2
      );
      cells.push(poly);
    }
    pkgCellsByPart.set(partId, cells);
  }

  const p1 = drawSlabPlate(gSlab1, ox, slabYs[1], a, U, V, thicks[1], {
    topFill: INK.paper,
    leftFill: INK.ground,
    rightFill: INK.groundDeep,
    gridStep: 2,
  });
  const gPieceEdges = svgEl("g", { class: "iso-floor-edges iso-floor-edges--pieces" }, gSlab1);
  const pieceFootprints = new Map<string, BoxFootprint>();
  const placedPieces: PlacedPiece[] = [];

  for (const partId of orderedParts) {
    const part = M.nodes[partId],
      box = partCoords.get(partId);
    if (!part || !box || !part.children.length) continue;
    const n = part.children.length,
      subCols = Math.ceil(Math.sqrt(n)),
      subRows = Math.ceil(n / subCols);
    const pad = 0.14,
      cellU = (box.du - pad * (subRows - 1)) / subRows,
      cellV = (box.dv - pad * (subCols - 1)) / subCols;
    for (let i = 0; i < n; i++) {
      const pieceId = part.children[i],
        piece = M.nodes[pieceId];
      if (!piece) continue;
      const sr = Math.floor(i / subCols),
        sc = i % subCols;
      const pBox: BoxFootprint = {
        u: box.u + sr * (cellU + pad),
        v: box.v + sc * (cellV + pad),
        du: Math.max(0.24, cellU),
        dv: Math.max(0.24, cellV),
      };
      pieceFootprints.set(pieceId, pBox);
      const outside = ctx.outsideKinds.includes(piece.kind);
      const g = svgEl(
        "g",
        {
          class: "iso-block iso-piece" + (outside ? " is-outside" : ""),
          "data-id": pieceId,
          "data-part": partId,
          tabindex: "0",
          role: "button",
          "aria-label": piece.name + " inside " + part.name,
        },
        gSlab1
      );
      const geom = drawIsoBlock(
        g,
        ox,
        slabYs[1],
        a,
        pBox.u,
        pBox.v,
        pBox.du,
        pBox.dv,
        7,
        {
          top: outside ? INK.bluePale : INK.paper,
          left: outside ? "#C9E3FA" : INK.sideLeft,
          right: outside ? "#E0F0FD" : INK.sideRight,
          stroke: outside ? INK.blue : INK.edge,
        },
        0.8
      );
      placedPieces.push({
        id: pieceId,
        partId,
        node: piece,
        outside,
        box: pBox,
        centerTop: geom.centerTop,
        el: g,
      });
    }
  }

  const pieceEdgeEls: { edge: StackEdge; g: SVGGElement; path: SVGPathElement }[] = [];
  ctx.pieceEdges.forEach((edge, idx) => {
    const fa = pieceFootprints.get(edge.from),
      fb = pieceFootprints.get(edge.to);
    if (!fa || !fb) return;
    const rPts = floorRoutePts(ox, slabYs[1], a, fa, fb, ((idx % 3) - 1) * 0.04);
    const d = rPts.map(([x, y], i) => (i ? "L" : "M") + x.toFixed(1) + "," + y.toFixed(1)).join("");
    const g = svgEl(
      "g",
      {
        class: "iso-edge iso-edge--piece",
        "data-from": edge.from,
        "data-to": edge.to,
        "data-part": edge.partId ?? "",
      },
      gPieceEdges
    );
    const path = svgEl(
      "path",
      {
        class: "iso-edge-line",
        d,
        fill: "none",
        "marker-end": "url(#stk-q2)",
        ...(edge.bi ? { "marker-start": "url(#stk-q2)" } : {}),
      },
      g
    );
    svgEl("path", { class: "iso-edge-flow", d, fill: "none" }, g);
    pieceEdgeEls.push({ edge, g, path });
  });

  const p0 = drawSlabPlate(gSlab0, ox, slabYs[0], a, U, V, thicks[0], {
    topFill: INK.paper,
    leftFill: INK.ground,
    rightFill: INK.groundDeep,
    gridStep: 1,
  });
  const gTopEdges = svgEl("g", { class: "iso-floor-edges iso-floor-edges--top" }, gSlab0);

  const topEdgeEls: {
    edge: StackEdge;
    g: SVGGElement;
    path: SVGPathElement;
    uvPts: [number, number][];
  }[] = [];
  for (const edge of ctx.topEdges) {
    const key = edge.key ?? edge.from + "⇄" + edge.to;
    const uvPts = routedUV.get(key);
    if (!uvPts || uvPts.length < 2) continue;
    const rPts = uvPts.map(([u, v]) => iso(ox, slabYs[0], a, u, v));
    const d = rPts.map(([x, y], i) => (i ? "L" : "M") + x.toFixed(1) + "," + y.toFixed(1)).join("");
    const g = svgEl(
      "g",
      {
        class: "iso-edge iso-edge--top",
        "data-key": key,
        "data-from": edge.from,
        "data-to": edge.to,
      },
      gTopEdges
    );
    const path = svgEl(
      "path",
      {
        class: "iso-edge-line",
        d,
        fill: "none",
        ...(edge.un ? {} : { "marker-end": "url(#stk-q)" }),
        ...(edge.bi && !edge.un ? { "marker-start": "url(#stk-q)" } : {}),
      },
      g
    );
    svgEl("path", { class: "iso-edge-flow", d, fill: "none" }, g);
    topEdgeEls.push({ edge, g, path, uvPts });
  }

  const placedParts: PlacedPart[] = [];
  const gPartLabels = svgEl("g", { class: "iso-part-labels", "aria-hidden": "true" }, gSlab0);
  for (const partId of orderedParts) {
    const node = M.nodes[partId],
      box = partCoords.get(partId);
    if (!node || !box) continue;
    const outside = isOutsidePart(ctx, partId);
    const g = svgEl(
      "g",
      {
        class: "iso-block iso-part" + (outside ? " is-outside" : ""),
        "data-id": partId,
        tabindex: "0",
        role: "button",
        "aria-label": "Open " + node.name,
      },
      gSlab0
    );
    const geom = drawIsoBlock(
      g,
      ox,
      slabYs[0],
      a,
      box.u,
      box.v,
      box.du,
      box.dv,
      10,
      {
        top: outside ? INK.bluePale : INK.paper,
        left: outside ? "#C9E3FA" : INK.sideLeft,
        right: outside ? "#E0F0FD" : INK.sideRight,
        stroke: outside ? INK.blue : INK.ink,
      },
      1.15
    );
    placedParts.push({
      id: partId,
      node,
      outside,
      box,
      centerTop: geom.centerTop,
      centerBase: geom.centerBase,
      el: g,
    });

    const nameLines = shortBlockLines(node.name);
    const [lx, ly] = geom.centerTop;
    const lbl = svgEl(
      "text",
      {
        class: "iso-blk-label" + (cb.isAgentName(node) ? " is-agent" : ""),
        "data-id": partId,
        x: lx.toFixed(1),
        y: (ly - (nameLines.length > 1 ? 3 : -3.5)).toFixed(1),
        "text-anchor": "middle",
      },
      gPartLabels
    );
    nameLines.forEach((ln, li) => {
      svgEl("tspan", { x: lx.toFixed(1), dy: li ? 11.5 : 0 }, lbl, ln);
    });
  }
  const gTopEdgesLit = svgEl(
    "g",
    { class: "iso-floor-edges iso-floor-edges--lit", "aria-hidden": "true" },
    gSlab0
  );
  gSlab0.appendChild(gPartLabels);

  (window as any).__slabCheck = {
    blocks: Object.fromEntries([...partCoords.entries()]),
    edges: topEdgeEls.map((e) => ({
      key: e.edge.key ?? e.edge.from + "⇄" + e.edge.to,
      from: e.edge.from,
      to: e.edge.to,
      uvPts: e.uvPts,
    })),
  };

  const slab2Sub = [
    counts.depth2Internal ? counts.depth2Internal + " pieces" : "",
    counts.depth2Outside ? counts.depth2Outside + " outside services" : "",
    counts.depth2Other ? counts.depth2Other + " resources" : "",
  ]
    .filter(Boolean)
    .join(" · ");
  const slabMeta = [
    {
      idx: 0,
      corner: p0.pU0,
      num: "01",
      title: "THE WHOLE SYSTEM",
      sub: counts.parts + " parts · " + topEdgeEls.length + " drawn lines",
      action: "OPEN TOP VIEW →",
      onClick: () => cb.onOpenRoom(ROOT, null, captureMorph(0)),
    },
    {
      idx: 1,
      corner: p1.pU0,
      num: "02",
      title: counts.level2Title,
      sub: slab2Sub,
      action: "OPEN " + counts.primaryPartName.toUpperCase() + " →",
      onClick: () => cb.onOpenRoom(counts.primaryPartId, null, captureMorph(1)),
    },
    ...(counts.leaves > 0
      ? [
          {
            idx: 2,
            corner: p2.pU0,
            num: "03",
            title: counts.level3Title,
            sub: counts.leafSummary,
            action: counts.leafColorKey,
            onClick: () => cb.onOpenRoom(ROOT, null, captureMorph(2)),
          },
        ]
      : []),
    ...(hasSlab3
      ? [
          {
            idx: 3,
            corner: p3.pU0,
            num: "04",
            title: "SOURCE CODE",
            sub: counts.sourceFiles.toLocaleString() + " files · main " + ctx.commitShort,
            action: "GROUPED UNDER EACH PART",
            onClick: () => cb.onOpenRoom(ROOT, null, captureMorph(3)),
          },
        ]
      : []),
  ];
  for (const m of slabMeta) {
    const cg = svgEl(
      "g",
      {
        class: "iso-callout iso-callout--" + m.idx,
        tabindex: "0",
        role: "button",
        "aria-label": m.title + ": " + m.sub,
      },
      gLabels
    );
    const y = m.corner[1] + 22;
    svgEl(
      "line",
      {
        x1: m.corner[0] + 6,
        y1: m.corner[1] + 8,
        x2: labelX - 16,
        y2: y,
        stroke: INK.edge,
        "stroke-width": 1,
      },
      cg
    );
    svgEl("circle", { cx: m.corner[0] + 6, cy: m.corner[1] + 8, r: 2.5, fill: INK.ink }, cg);
    svgEl("rect", { x: labelX - 10, y: y - 16, width: 340, height: 62, fill: "transparent" }, cg);
    svgEl("text", { x: labelX, y: y + 3, class: "iso-callout__num" }, cg, m.num);
    svgEl("text", { x: labelX + 26, y: y + 3, class: "iso-callout__title" }, cg, m.title);
    svgEl("text", { x: labelX + 26, y: y + 20, class: "iso-callout__sub" }, cg, m.sub);
    svgEl(
      "text",
      { x: labelX + 26, y: y + 37, class: "iso-callout__act" + (m.idx <= 1 ? " is-link" : "") },
      cg,
      m.action
    );
    cg.addEventListener("pointerenter", () => {
      if (cb.isHoverGated()) return;
      slabGroups[m.idx].classList.add("is-hover");
      cg.classList.add("is-hover");
    });
    cg.addEventListener("pointerleave", () => {
      slabGroups[m.idx].classList.remove("is-hover");
      cg.classList.remove("is-hover");
    });
    cg.addEventListener("click", m.onClick);
    cg.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        m.onClick();
      }
    });
  }

  const readout = document.createElement("div");
  readout.className = "stack-readout";
  readout.hidden = true;
  svgWrap.appendChild(readout);

  const showReadout = (
    title: string,
    meta: string,
    desc: string,
    isAgent: boolean,
    linesHtml: string
  ) => {
    readout.innerHTML =
      '<div class="stack-readout__name' +
      (isAgent ? " is-agent" : "") +
      '">' +
      escHtml(title) +
      "</div>" +
      '<div class="stack-readout__meta">' +
      escHtml(meta) +
      "</div>" +
      (desc ? '<div class="stack-readout__desc">' + escHtml(desc) + "</div>" : "") +
      (linesHtml ? '<ul class="stack-readout__lines">' + linesHtml + "</ul>" : "") +
      '<div class="stack-readout__hint">Click to turn flat &amp; open →</div>';
    readout.hidden = false;
  };
  const hideReadout = () => {
    readout.hidden = true;
  };

  const highlightPart = (partId: string | null, anchorPiece?: PlacedPiece) => {
    gBeams.replaceChildren();
    gTopEdgesLit.replaceChildren();
    const anyLit = !!partId;
    gTopEdges.classList.toggle("is-tracing", anyLit);
    gPieceEdges.classList.toggle("is-tracing", anyLit);

    const neighborParts = new Set<string>();
    const litLines: string[] = [];
    for (const item of topEdgeEls) {
      const lit = !!partId && (item.edge.from === partId || item.edge.to === partId);
      item.g.classList.toggle("is-lit", lit);
      if (!item.edge.un)
        item.path.setAttribute("marker-end", lit ? "url(#stk-lit)" : "url(#stk-q)");
      if (item.edge.bi && !item.edge.un)
        item.path.setAttribute("marker-start", lit ? "url(#stk-lit)" : "url(#stk-q)");
      if (lit) {
        neighborParts.add(item.edge.from);
        neighborParts.add(item.edge.to);
        gTopEdgesLit.appendChild(item.g.cloneNode(true));
        const otherId = item.edge.from === partId ? item.edge.to : item.edge.from;
        const dir = item.edge.un ? "—" : item.edge.bi ? "⇄" : item.edge.from === partId ? "→" : "←";
        const otherName = M.nodes[otherId]?.name ?? otherId;
        const lbl = item.edge.label
          ? '<span class="stack-readout__lbl' +
            (item.edge.agentLabel ? " is-agent" : "") +
            '">' +
            escHtml(item.edge.label) +
            "</span>"
          : "";
        litLines.push(
          '<li><span class="stack-readout__dir">' +
            dir +
            "</span> <b>" +
            escHtml(otherName) +
            "</b>" +
            (lbl ? " — " + lbl : "") +
            "</li>"
        );
      }
    }
    for (const item of pieceEdgeEls) {
      const lit = anchorPiece
        ? item.edge.from === anchorPiece.id || item.edge.to === anchorPiece.id
        : !!partId && item.edge.partId === partId;
      item.g.classList.toggle("is-lit", lit);
      item.path.setAttribute("marker-end", lit ? "url(#stk-lit2)" : "url(#stk-q2)");
      if (item.edge.bi)
        item.path.setAttribute("marker-start", lit ? "url(#stk-lit2)" : "url(#stk-q2)");
    }

    for (const p of placedParts) {
      p.el.classList.toggle("is-lit", p.id === partId);
      p.el.classList.toggle("is-neighbor", p.id !== partId && neighborParts.has(p.id));
    }
    for (const lbl of gPartLabels.querySelectorAll<SVGTextElement>(".iso-blk-label")) {
      lbl.classList.toggle("is-lit", lbl.dataset.id === partId);
    }
    for (const pc of placedPieces) {
      const lit = anchorPiece ? pc.id === anchorPiece.id : pc.partId === partId;
      const related = !anchorPiece && pc.partId === partId;
      pc.el.classList.toggle("is-lit", lit);
      pc.el.classList.toggle("is-related", related);
    }
    for (const [pid, cells] of pkgCellsByPart) {
      const on = pid === partId;
      for (const c of cells) c.classList.toggle("is-lit", on);
    }
    for (const [pid, fg] of fileDotsByPart) fg.classList.toggle("is-lit", pid === partId);

    if (!partId) {
      hideReadout();
      return;
    }
    const p = placedParts.find((x) => x.id === partId);
    if (p) {
      const [bx, by] = p.centerBase;
      const y1 = by + (slabYs[1] - slabYs[0]),
        y2 = by + (slabYs[2] - slabYs[0]),
        y3 = by + (slabYs[3] - slabYs[0]);
      svgEl(
        "line",
        {
          x1: bx,
          y1: by + 2,
          x2: bx,
          y2: y1 - 4,
          stroke: INK.orange,
          "stroke-width": 1.5,
          "stroke-dasharray": "3 3",
        },
        gBeams
      );
      svgEl(
        "line",
        {
          x1: bx,
          y1: y1 + 4,
          x2: bx,
          y2: y2 - 4,
          stroke: INK.orange,
          "stroke-width": 1.15,
          "stroke-dasharray": "2 3",
          opacity: "0.75",
        },
        gBeams
      );
      svgEl(
        "line",
        {
          x1: bx,
          y1: y2 + 4,
          x2: bx,
          y2: y3 - 4,
          stroke: INK.blue,
          "stroke-width": 1,
          "stroke-dasharray": "2 4",
          opacity: "0.55",
        },
        gBeams
      );
      svgEl("circle", { cx: bx, cy: y1, r: 2.8, fill: INK.orange }, gBeams);
      svgEl("circle", { cx: bx, cy: y2, r: 2.4, fill: INK.orange }, gBeams);
      svgEl("circle", { cx: bx, cy: y3, r: 2.0, fill: INK.blue }, gBeams);

      if (anchorPiece) {
        const kids = anchorPiece.node.children.length;
        showReadout(
          anchorPiece.node.name,
          "PIECE INSIDE " +
            p.node.name.toUpperCase() +
            " · " +
            kids +
            (kids === 1 ? " ITEM" : " ITEMS"),
          ctx.model.nodes[anchorPiece.id]?.note ?? cb.getNodeDescription(anchorPiece.id),
          cb.isAgentName(anchorPiece.node),
          ""
        );
      } else {
        const kids = p.node.children.length,
          leaves = leafCount(M, p.id);
        showReadout(
          p.node.name,
          p.outside
            ? "OUTSIDE SERVICE · " + kids + (kids === 1 ? " SERVICE" : " SERVICES")
            : "PART · " + kids + " PIECES · " + leaves + " ITEMS",
          p.node.note ?? cb.getNodeDescription(p.id),
          cb.isAgentName(p.node),
          litLines.join("")
        );
      }
    }
  };

  for (const p of placedParts) {
    const open = () => {
      const morph = captureMorph(p.node.children.length > 0 && p.node.division ? 1 : 0);
      if (p.node.children.length > 0 && p.node.division) cb.onOpenRoom(p.id, null, morph);
      else cb.onOpenRoom(ROOT, p.id, morph);
    };
    p.el.addEventListener("pointerenter", () => {
      if (!cb.isHoverGated()) highlightPart(p.id);
    });
    p.el.addEventListener("pointerleave", () => highlightPart(null));
    p.el.addEventListener("focus", () => highlightPart(p.id));
    p.el.addEventListener("blur", () => highlightPart(null));
    p.el.addEventListener("click", (e) => {
      e.stopPropagation();
      open();
    });
    p.el.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        e.stopPropagation();
        open();
      }
    });
  }
  for (const pc of placedPieces) {
    const open = () => cb.onOpenRoom(pc.partId, pc.id, captureMorph(1));
    pc.el.addEventListener("pointerenter", () => {
      if (!cb.isHoverGated()) highlightPart(pc.partId, pc);
    });
    pc.el.addEventListener("pointerleave", () => highlightPart(null));
    pc.el.addEventListener("focus", () => highlightPart(pc.partId, pc));
    pc.el.addEventListener("blur", () => highlightPart(null));
    pc.el.addEventListener("click", (e) => {
      e.stopPropagation();
      open();
    });
    pc.el.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        e.stopPropagation();
        open();
      }
    });
  }
  gSlab0.addEventListener("click", () => cb.onOpenRoom(ROOT, null, captureMorph(0)));
  gSlab1.addEventListener("click", () =>
    cb.onOpenRoom(counts.primaryPartId, null, captureMorph(1))
  );
  gSlab2.addEventListener("click", () => cb.onOpenRoom(ROOT, null, captureMorph(2)));
  gSlab3.addEventListener("click", () => cb.onOpenRoom(ROOT, null, captureMorph(3)));

  wrap.appendChild(svgWrap);
  wrap.appendChild(roomLinks(topIds, "stack-phone-rooms", "System parts"));

  const footer = document.createElement("div");
  footer.className = "stack-hero__foot";
  const keyRow = document.createElement("div");
  keyRow.className = "stack-key";
  keyRow.innerHTML =
    '<span class="stack-key__item"><i class="sw sw--paper"></i> Code part / piece</span>' +
    '<span class="stack-key__item"><i class="sw sw--pale"></i> Outside service</span>' +
    '<span class="stack-key__item"><i class="sw sw--blue"></i> ' +
    escHtml(counts.blueLegend) +
    "</span>" +
    '<span class="stack-key__item"><i class="sw sw--orange"></i> Hovered / active path</span>' +
    '<span class="stack-key__note">Block height is uniform per level.</span>';
  footer.appendChild(keyRow);
  wrap.appendChild(footer);
  container.appendChild(wrap);
  return { focusPart: (id) => highlightPart(id) };
}

export interface RailHandle {
  highlightBox: (nodeId: string | null) => void;
}

export function renderStackRail(
  rail: HTMLElement,
  ctx: StackContext,
  path: string[],
  selectedId: string | null,
  cb: StackCallbacks
): RailHandle {
  const M = ctx.model;
  rail.replaceChildren();

  const topBtn = document.createElement("button");
  topBtn.type = "button";
  topBtn.id = "rail-stack-btn";
  topBtn.className = "rail-stack-btn";
  topBtn.title = "Return to the 3D stack overview (Esc)";
  topBtn.innerHTML =
    '<span class="rail-stack-btn__icon" aria-hidden="true">◫</span><span>3D STACK</span>';
  topBtn.onclick = () => cb.onReturnToStack();
  rail.appendChild(topBtn);

  const depth = Math.min(3, Math.max(0, path.length - 1));
  const activePartId = path[1] ?? null;
  const levels = [
    { idx: 0, num: "01", label: "SYSTEM", roomId: ROOT, name: "Top view" },
    {
      idx: 1,
      num: "02",
      label: "PART",
      roomId: path[1] ?? null,
      name: path[1] ? (M.nodes[path[1]]?.name ?? path[1]) : "Parts",
    },
    {
      idx: 2,
      num: "03",
      label: "PIECE",
      roomId: path[2] ?? null,
      name: path[2] ? (M.nodes[path[2]]?.name ?? path[2]) : "Pieces",
    },
    {
      idx: 3,
      num: "04",
      label: "CODE",
      roomId: path[3] ?? null,
      name: path[3] ? (M.nodes[path[3]]?.name ?? path[3]) : "Source",
    },
  ];

  const svgW = 112,
    svgH = 268;
  const svg = svgEl(
    "svg",
    {
      class: "rail-svg",
      viewBox: "0 0 " + svgW + " " + svgH,
      role: "navigation",
      "aria-label": "Live stack levels",
    },
    rail
  );
  const U = 20,
    V = 20,
    a = 2.35,
    ox = 56;
  const ys = [14, 78, 142, 206];

  const topIds = M.nodes[ROOT]?.children ?? [];
  const partCoords = computePartFootprints(ctx, U, V);
  const orderedParts = topIds
    .filter((id) => partCoords.has(id))
    .sort((aId, bId) => {
      const ca = partCoords.get(aId)!,
        cb = partCoords.get(bId)!;
      return ca.u + ca.v - (cb.u + cb.v);
    });

  const railBlockEls = new Map<string, SVGGElement>();
  const pipLayer = svgEl("g", { class: "rail-pip-layer", "aria-hidden": "true" }, svg);

  for (let i = 3; i >= 0; i--) {
    const lv = levels[i];
    const isActive = i === depth,
      isAbove = i < depth,
      isBelow = i > depth;
    const g = svgEl(
      "g",
      {
        class:
          "rail-slab" +
          (isActive ? " is-active" : "") +
          (isAbove ? " is-above" : "") +
          (isBelow ? " is-below" : ""),
        "data-level": String(i),
      },
      svg
    );
    const y = ys[i] + (isActive ? -2 : 0);
    drawSlabPlate(g, ox, y, a, U, V, isActive ? 6 : 5, {
      topFill: isActive ? "#FFF7F2" : isAbove ? "#F4F9FE" : INK.paper,
      leftFill: isActive ? INK.pinLeft : isAbove ? INK.ground : "#EAEFF5",
      rightFill: isActive ? INK.pinRight : isAbove ? INK.groundDeep : "#F4F6F9",
      stroke: isActive ? INK.orange : isAbove ? INK.blue : "rgba(26,26,26,0.42)",
      strokeWidth: isActive ? 1.2 : 0.85,
      gridStep: 6,
      gridColor: isActive ? "rgba(220,58,0,0.16)" : "#DCE4EE",
    });

    if (i === 0) {
      for (const pid of orderedParts) {
        const node = M.nodes[pid],
          box = partCoords.get(pid);
        if (!node || !box) continue;
        const outside = isOutsidePart(ctx, pid),
          isCur = pid === activePartId;
        const bg = svgEl(
          "g",
          {
            class: "rail-blk" + (isCur ? " is-cur" : ""),
            "data-id": pid,
            tabindex: "0",
            role: "button",
            "aria-label": "Open " + node.name,
          },
          g
        );
        svgEl("title", {}, bg, node.name + " (click to open)");
        drawIsoBlock(
          bg,
          ox,
          y,
          a,
          box.u,
          box.v,
          box.du,
          box.dv,
          3.2,
          {
            top: isCur ? INK.tested : outside ? INK.bluePale : INK.paper,
            left: isCur ? INK.pinLeft : outside ? "#C9E3FA" : INK.sideLeft,
            right: isCur ? INK.pinRight : outside ? "#E0F0FD" : INK.sideRight,
            stroke: isCur ? INK.orange : outside ? INK.blue : INK.edge,
          },
          0.55
        );
        bg.addEventListener("click", (e) => {
          e.stopPropagation();
          if (node.children.length > 0 && node.division) cb.onOpenRoom(pid, null);
          else cb.onOpenRoom(ROOT, pid);
        });
        railBlockEls.set(pid, bg);
      }
    } else if (i === 1) {
      for (const pid of orderedParts) {
        const part = M.nodes[pid],
          box = partCoords.get(pid);
        if (!part || !box || !part.children.length) continue;
        const n = part.children.length,
          subCols = Math.ceil(Math.sqrt(n)),
          subRows = Math.ceil(n / subCols);
        const cellU = box.du / subRows,
          cellV = box.dv / subCols,
          inActivePart = pid === activePartId;
        for (let k = 0; k < n; k++) {
          const pieceId = part.children[k],
            piece = M.nodes[pieceId];
          if (!piece) continue;
          const sr = Math.floor(k / subCols),
            sc = k % subCols;
          const bg = svgEl(
            "g",
            {
              class: "rail-blk rail-blk--piece" + (inActivePart ? " is-in-part" : ""),
              "data-id": pieceId,
              "data-part": pid,
            },
            g
          );
          svgEl("title", {}, bg, piece.name + " (" + part.name + ")");
          drawIsoBlock(
            bg,
            ox,
            y,
            a,
            box.u + sr * cellU + 0.04,
            box.v + sc * cellV + 0.04,
            Math.max(0.18, cellU - 0.08),
            Math.max(0.18, cellV - 0.08),
            2.2,
            {
              top: inActivePart ? "#FFE2D1" : INK.paper,
              left: inActivePart ? INK.pinLeft : INK.sideLeft,
              right: inActivePart ? INK.pinRight : INK.sideRight,
              stroke: inActivePart ? INK.orange : "rgba(26,26,26,0.45)",
            },
            0.4
          );
          bg.addEventListener("click", (e) => {
            e.stopPropagation();
            cb.onOpenRoom(pid, pieceId);
          });
          railBlockEls.set(pieceId, bg);
        }
      }
    } else if (i === 2) {
      for (const pid of orderedParts) {
        const box = partCoords.get(pid);
        if (!box || isOutsidePart(ctx, pid)) continue;
        const isCur = pid === activePartId;
        svgEl(
          "polygon",
          {
            points: pts([
              iso(ox, y, a, box.u, box.v),
              iso(ox, y, a, box.u + box.du, box.v),
              iso(ox, y, a, box.u + box.du, box.v + box.dv),
              iso(ox, y, a, box.u, box.v + box.dv),
            ]),
            fill: isCur ? INK.orange : INK.blue75,
            opacity: isCur ? "0.75" : "0.45",
          },
          g
        );
      }
    }
    if (isAbove && lv.roomId) g.addEventListener("click", () => cb.onGoUpTo(lv.roomId!));
    else if (isActive && depth === 0) g.addEventListener("click", () => cb.onReturnToStack());
  }
  svg.appendChild(pipLayer);

  const list = document.createElement("div");
  list.className = "rail-levels";
  for (const lv of levels) {
    const isActive = lv.idx === depth,
      isAbove = lv.idx < depth;
    const row = document.createElement(isAbove ? "button" : "div");
    if (row instanceof HTMLButtonElement) {
      row.type = "button";
      row.onclick = () => {
        if (lv.roomId) cb.onGoUpTo(lv.roomId);
      };
    }
    row.className =
      "rail-level" +
      (isActive ? " is-active" : "") +
      (isAbove ? " is-above" : "") +
      (lv.idx > depth ? " is-below" : "");
    row.innerHTML =
      '<span class="rail-level__num">' +
      lv.num +
      '</span><span class="rail-level__body"><span class="rail-level__kind">' +
      escHtml(lv.label) +
      '</span><span class="rail-level__name">' +
      escHtml(lv.name) +
      "</span></span>";
    list.appendChild(row);
  }
  rail.appendChild(list);

  const underBox = document.createElement("div");
  underBox.className = "rail-under";
  underBox.hidden = true;
  rail.appendChild(underBox);

  const highlightBox = (nodeId: string | null) => {
    pipLayer.replaceChildren();
    for (const [id, el] of railBlockEls) el.classList.toggle("is-lit", id === nodeId);
    const targetId = nodeId ?? selectedId;
    if (!targetId || !M.nodes[targetId]) {
      underBox.hidden = true;
      return;
    }
    const node = M.nodes[targetId],
      kids = node.children.length;
    const partKey = partCoords.has(targetId) ? targetId : activePartId;
    const box = partKey ? partCoords.get(partKey) : null;
    if (box && depth < 3) {
      const yAct = ys[depth] - 2;
      const [bx, by] = iso(ox, yAct, a, box.u + box.du / 2, box.v + box.dv / 2, 0);
      const yNext = ys[depth + 1] + (by - yAct);
      svgEl(
        "line",
        {
          x1: bx,
          y1: by + 2,
          x2: bx,
          y2: yNext,
          stroke: INK.orange,
          "stroke-width": 1.3,
          "stroke-dasharray": "2 2",
        },
        pipLayer
      );
      svgEl("circle", { cx: bx, cy: yNext, r: 2.2, fill: INK.orange }, pipLayer);
    }
    underBox.innerHTML =
      '<div class="rail-under__title">' +
      escHtml(node.name) +
      '</div><div class="rail-under__sub">' +
      (kids > 0 && depth < 3
        ? kids + (kids === 1 ? " box" : " boxes") + " on slab 0" + (depth + 2)
        : node.code
          ? "Source code attached"
          : "Selected") +
      "</div>";
    underBox.hidden = false;
  };
  highlightBox(selectedId);
  return { highlightBox };
}

export function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" && window.matchMedia?.("(prefers-reduced-motion: reduce)").matches
  );
}

export function runTurnToFlatMorph(
  canvasEl: HTMLElement,
  railEl: HTMLElement,
  morph?: StackMorphSnapshot | null
) {
  if (prefersReducedMotion()) return;
  const dst = canvasEl.getBoundingClientRect();
  if (!dst.width || !dst.height) return;
  const dx = morph
    ? morph.slabRect.left + morph.slabRect.width / 2 - (dst.left + dst.width / 2)
    : 0;
  const dy = morph
    ? morph.slabRect.top + morph.slabRect.height / 2 - (dst.top + dst.height / 2)
    : 20;
  const sx = morph ? Math.max(0.32, Math.min(0.82, morph.slabRect.width / dst.width)) : 0.68;
  const sy = morph ? Math.max(0.28, Math.min(0.75, morph.slabRect.height / dst.height)) : 0.52;
  canvasEl.animate(
    [
      {
        transform:
          "translate(" +
          dx.toFixed(1) +
          "px," +
          dy.toFixed(1) +
          "px) perspective(1400px) rotateX(54deg) rotateZ(-28deg) scale(" +
          sx.toFixed(3) +
          "," +
          sy.toFixed(3) +
          ")",
        opacity: 0.72,
      },
      {
        transform: "translate(0px,0px) perspective(1400px) rotateX(0deg) rotateZ(0deg) scale(1,1)",
        opacity: 1,
      },
    ],
    { duration: 500, easing: "cubic-bezier(0.22, 1, 0.36, 1)", fill: "both" }
  );
  if (morph) {
    for (const node of canvasEl.querySelectorAll<SVGGElement>("g.node[data-id]")) {
      const srcBox = morph.blockRects.get(node.dataset.id!);
      if (!srcBox) continue;
      const dstBox = node.getBoundingClientRect();
      const bdx = (srcBox.left + srcBox.width / 2 - (dstBox.left + dstBox.width / 2)) * 0.35;
      const bdy = (srcBox.top + srcBox.height / 2 - (dstBox.top + dstBox.height / 2)) * 0.35;
      node.animate(
        [
          { transform: "translate(" + bdx.toFixed(1) + "px," + bdy.toFixed(1) + "px) scale(0.82)" },
          { transform: "translate(0px,0px) scale(1)" },
        ],
        { duration: 500, easing: "cubic-bezier(0.22, 1, 0.36, 1)" }
      );
    }
  }
  for (const edge of canvasEl.querySelectorAll<SVGGElement>("g.edge")) {
    edge.animate(
      [
        { opacity: 0, offset: 0 },
        { opacity: 0, offset: 0.38 },
        { opacity: 1, offset: 1 },
      ],
      { duration: 500, easing: "ease-out" }
    );
  }
  const railDst = railEl.getBoundingClientRect();
  const rdx = morph
    ? Math.min(
        260,
        morph.stackRect.left + morph.stackRect.width * 0.32 - (railDst.left + railDst.width / 2)
      )
    : 120;
  railEl.animate(
    [
      { transform: "translateX(" + rdx.toFixed(1) + "px) scale(1.18)", opacity: 0.35 },
      { transform: "translateX(0px) scale(1)", opacity: 1 },
    ],
    { duration: 480, easing: "cubic-bezier(0.22, 1, 0.36, 1)" }
  );
}

export function runTurnToStackMorph(
  stackEl: HTMLElement,
  flatSvgClone: SVGSVGElement | null,
  fromRect: DOMRect | null,
  targetLevelIdx: number
) {
  if (prefersReducedMotion()) return;
  const targetSlab = stackEl.querySelector<SVGGElement>(
    ".iso-slab--" + Math.min(3, Math.max(0, targetLevelIdx))
  );
  if (flatSvgClone && fromRect && fromRect.width > 0 && targetSlab) {
    const dst = targetSlab.getBoundingClientRect();
    const dx = dst.left + dst.width / 2 - (fromRect.left + fromRect.width / 2);
    const dy = dst.top + dst.height / 2 - (fromRect.top + fromRect.height / 2);
    const sx = Math.max(0.28, Math.min(0.8, dst.width / fromRect.width));
    const sy = Math.max(0.22, Math.min(0.7, dst.height / fromRect.height));
    const ghost = document.createElement("div");
    ghost.className = "morph-ghost";
    ghost.style.left = fromRect.left + "px";
    ghost.style.top = fromRect.top + "px";
    ghost.style.width = fromRect.width + "px";
    ghost.style.height = fromRect.height + "px";
    flatSvgClone.style.width = "100%";
    flatSvgClone.style.height = "100%";
    ghost.appendChild(flatSvgClone);
    document.body.appendChild(ghost);
    const anim = ghost.animate(
      [
        {
          transform:
            "translate(0px,0px) perspective(1400px) rotateX(0deg) rotateZ(0deg) scale(1,1)",
          opacity: 0.96,
        },
        {
          transform:
            "translate(" +
            dx.toFixed(1) +
            "px," +
            dy.toFixed(1) +
            "px) perspective(1400px) rotateX(54deg) rotateZ(-28deg) scale(" +
            sx.toFixed(3) +
            "," +
            sy.toFixed(3) +
            ")",
          opacity: 0.08,
        },
      ],
      { duration: 480, easing: "cubic-bezier(0.32, 0, 0.2, 1)", fill: "forwards" }
    );
    anim.onfinish = () => ghost.remove();
  }
  stackEl.animate(
    [
      { transform: "scale(0.96)", opacity: 0.45 },
      { transform: "scale(1)", opacity: 1 },
    ],
    { duration: 460, easing: "cubic-bezier(0.22, 1, 0.36, 1)" }
  );
}

export function animateDepthStep(stageEl: HTMLElement, direction: "down" | "up") {
  if (prefersReducedMotion()) return;
  stageEl.animate(
    [
      {
        opacity: 0.35,
        transform:
          direction === "down"
            ? "perspective(1200px) scale(0.93) translateY(14px)"
            : "perspective(1200px) scale(1.05) translateY(-12px)",
      },
      { opacity: 1, transform: "perspective(1200px) scale(1) translateY(0px)" },
    ],
    { duration: 280, easing: "cubic-bezier(0.22, 1, 0.36, 1)" }
  );
}
