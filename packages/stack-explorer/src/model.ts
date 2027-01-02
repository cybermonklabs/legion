export interface SourceSpan {
  start_line: number;
  end_line: number;
}
export type Cite = SourceSpanFields & {
  file?: string;
  line?: number;
  col?: number | null;
  symbol?: string;
  artifact?: string;
  pointer?: string;
  name?: string;
};
type SourceSpanFields = Partial<SourceSpan> & { span?: SourceSpan };
export type SourceExcerpt = [from: number, to: number, startColumn?: number, endColumn?: number];

export function factSourceSpan(cite: Cite): SourceSpan | undefined {
  const focus = cite.line ?? 1;
  const start = cite.span?.start_line ?? cite.start_line ?? focus;
  const end = cite.span?.end_line ?? cite.end_line;
  if (
    end === undefined ||
    !Number.isSafeInteger(focus) ||
    !Number.isSafeInteger(start) ||
    !Number.isSafeInteger(end) ||
    start < 1 ||
    start > focus ||
    end < focus
  )
    return;
  return { start_line: start, end_line: end };
}

export function sourceExcerptKey(cite: Cite): string {
  const at = `${cite.line ?? 1}:${cite.col ?? ""}`;
  const span = factSourceSpan(cite);
  return span ? `${at}:${span.start_line}-${span.end_line}` : at;
}
export interface KnownMissing {
  say: string;
  cites?: Cite[];
}
export interface OmittedSignal {
  row: string;
  from: string;
  to: string;
  channel: number;
  sites: number;
  why: string[];
  entries: { what?: string; why?: string; at?: Cite | string | null }[];
}
export type Source =
  | { kind: "generated"; module?: string; row?: string; gate?: string }
  | { kind: "recorded"; run: string; evidence: string; at?: string };

export interface FactNode {
  id: string;
  name: string;
  kind: string;
  layer: string | null;
  parent: string | null;
  code: (Cite & { file: string; line: number }) | null;
  unresolved: number;
  source: Source;
}

export interface FrameCount {
  bytes: number;
  count: number;
  ids?: { prefix: string; start: number; end: number };
}

export interface FactLine {
  id: string;
  kind: string;
  gates: string[];
  from: string;
  to: string;
  name: string;
  words: string | null;
  coupling: string | null;
  group: { key: string; words: string } | null;
  ends: { from: Cite[]; to: Cite[] };
  direction: string | null;
  crosses: unknown;
  resolvedBy: string | null;
  open?: string;
  frameCounts?: FrameCount[];
  sharedRegion?: string;
  signalSenders?: string[];
  sources: Source[];
  standIn: "from" | "to" | null;
  via?: unknown;
  written?: true;
  outsideEnds?: ("from" | "to")[];
  endNotes?: { from?: string; to?: string };
  sinceCheck?: "new" | "changed";
  checkedAt?: string;
  unresolvedAnchor?: true;
  uncountedBy?: string[];
}

function readOutsideEnds(c: any): ("from" | "to")[] | undefined {
  if (c.outside_ends === undefined) return undefined;
  const sides = c.outside_ends;
  if (
    !Array.isArray(sides) ||
    !sides.length ||
    sides.some((s) => s !== "from" && s !== "to") ||
    new Set(sides).size !== sides.length
  ) {
    throw new Error(`${c.id}: outside_ends ${JSON.stringify(sides)}: want "from", "to" or both`);
  }
  for (const side of sides)
    if (c.ends?.[side]?.length)
      throw new Error(`${c.id}: the ${side} end is outside the repository but cites code`);
  return sides;
}

export function hasOpenEnd(line: FactLine): boolean {
  return Boolean(line.open) || Object.values(line.ends).some((end: unknown) => end === "open");
}

export interface GateEntry {
  key: string;
  kind: string;
  group: string | null;
  passed: boolean;
  rows: number;
  rowsShown: number;
  fields?: { field: string; passed: boolean; claimed: number; right: number }[];
  need: number | null;
  why: string;
  review: { round?: number; by?: string; at?: string; reviewed?: number; real?: number } | null;
  words: string | null;
  coupling: string | null;
  sinceCheck?: { new: number; changed: number; removed: number };
  checked?: { commit: string; round: number | null };
}

export interface FaultFact {
  part: string;
  handler: string | null;
  fault_rows: string[];
  suspends: string[] | null;
  not_suspended: string[] | null;
  faulter_resumed: boolean | null;
  cites: Record<string, Cite[]>;
  not_found: { what: string; why: string }[];
}

export interface Facts {
  format: string;
  system: string;
  commit: string | null;
  builtAt: string | null;
  builtBy: string | null;
  sourceRoot: string | null;
  nodes: FactNode[];
  lines: FactLine[];
  gate: GateEntry[];
  heldBack: { kind: string; rows: number; why: string }[];
  dropped: number;
  insideCalls?: number;
  notes: { about: string; text: string; by: string; source: string }[];
}

export interface DivisionPart {
  id: string;
  name_by?: "person";
  claims?: { kind: string; says: string };
  name: string;
  in: string | null;
  pieces: string[];
  note?: string;
  used_for?: string;
  helpers?: boolean;
  helpers_note?: string;
}
export interface Division {
  format: string;
  division: string;
  system: string;
  levels: string[];
  parts: DivisionPart[];
  not_placed: { pieces: string[]; why: string }[];
}

export function gateLines(f: Facts): {
  shown: FactLine[];
  hidden: { line: FactLine; why: string }[];
  gateCheck: string[];
} {
  const byKey = new Map(f.gate.map((g) => [g.key, g]));
  const shown: FactLine[] = [];
  const hidden: { line: FactLine; why: string }[] = [];
  const gateCheck: string[] = [];
  const perKey = new Map<string, number>();
  for (const l of f.lines) {
    if (!l.gates.length) {
      hidden.push({ line: l, why: "the row names no gate entry" });
      continue;
    }
    const missing = l.gates.filter((k) => !byKey.has(k));
    const held = l.gates.filter((k) => byKey.has(k) && !byKey.get(k)!.passed);
    for (const k of l.gates) perKey.set(k, (perKey.get(k) ?? 0) + 1);
    if (missing.length) hidden.push({ line: l, why: `no gate entry ${missing.join(", ")}` });
    else if (held.length)
      hidden.push({ line: l, why: `held: ${held.map((k) => byKey.get(k)!.why).join("; ")}` });
    else shown.push(l);
  }
  for (const g of f.gate)
    if (g.passed && (perKey.get(g.key) ?? 0) !== g.rowsShown)
      gateCheck.push(
        `${g.key}: ${perKey.get(g.key) ?? 0} rows name it, the gate says ${g.rowsShown}`
      );
  return { shown, hidden, gateCheck };
}

export function globToRegex(p: string): RegExp {
  return new RegExp(
    "^" +
      p
        .split("*")
        .map((s) => s.replace(/[.+?^${}()|[\]\\]/g, "\\$&"))
        .join(".*") +
      "$"
  );
}

export interface Placement {
  target: Map<string, string>;
  viewParent: Map<string, string>;
  errors: string[];
  warnings: string[];
  emptyPatterns: { part: string; pattern: string }[];
  notPlacedCount: number[];
}

export const ROOT = "@root";

export function checkDivision(
  f: Facts,
  div: Division,
  pieces?: { id: string; parent: string | null }[]
): Placement {
  const errors: string[] = [];
  const warnings: string[] = [];
  const parts = new Map(div.parts.map((p) => [p.id, p]));
  if (parts.size !== div.parts.length) errors.push("two division parts have the same id");
  for (const p of div.parts) {
    if (p.in && !parts.has(p.in)) errors.push(`part ${p.id}: its "in" ${p.in} is not a part`);
    if (p.id.startsWith("np:") || p.id === ROOT) errors.push(`part id ${p.id} is reserved`);
  }
  const divAnc = (id: string): string[] => {
    const out: string[] = [];
    let cur = parts.get(id)?.in ?? null;
    const seen = new Set<string>();
    while (cur && !seen.has(cur)) {
      seen.add(cur);
      out.push(cur);
      cur = parts.get(cur)?.in ?? null;
    }
    return out;
  };
  const rules: { target: string; pattern: string; re: RegExp; hits: number }[] = [];
  for (const p of div.parts)
    for (const pat of p.pieces ?? [])
      rules.push({ target: p.id, pattern: pat, re: globToRegex(pat), hits: 0 });
  div.not_placed?.forEach((np, i) => {
    for (const pat of np.pieces)
      rules.push({ target: `np:${i}`, pattern: pat, re: globToRegex(pat), hits: 0 });
  });

  const all = pieces ?? f.nodes;
  const direct = new Map<string, string>();
  for (const n of all) {
    const hits = new Set<string>();
    const exact = new Set<string>();
    for (const r of rules)
      if (r.re.test(n.id)) {
        r.hits++;
        hits.add(r.target);
        if (!r.pattern.includes("*")) exact.add(r.target);
      }
    if (!hits.size) continue;
    let ts = exact.size ? [...exact] : [...hits];
    if (ts.length > 1) {
      const deepest = ts.filter(
        (t) => !ts.some((o) => o !== t && !o.startsWith("np:") && divAnc(o).includes(t))
      );
      if (
        deepest.length === 1 &&
        deepest.every((t) => ts.every((o) => o === t || divAnc(t).includes(o)))
      )
        ts = deepest;
    }
    if (ts.length > 1) errors.push(`${n.id} is taken by two parts: ${ts.join(", ")}`);
    direct.set(n.id, ts[0]);
  }
  const emptyPatterns = rules
    .filter((r) => r.hits === 0)
    .map((r) => ({ part: r.target, pattern: r.pattern }));
  for (const e of emptyPatterns) errors.push(`pattern ${e.pattern} in ${e.part} matches nothing`);

  const byId = new Map<string, { id: string; parent: string | null }>(all.map((n) => [n.id, n]));
  for (const n of f.nodes) if (!byId.has(n.id)) byId.set(n.id, n);
  const target = new Map<string, string>();
  const resolve = (id: string, seen = new Set<string>()): string | null => {
    if (target.has(id)) return target.get(id)!;
    if (direct.has(id)) return direct.get(id)!;
    const n = byId.get(id);
    if (!n?.parent || seen.has(id)) return null;
    seen.add(id);
    return resolve(n.parent, seen);
  };
  const unplaced: string[] = [];
  for (const n of byId.values()) {
    const t = resolve(n.id);
    if (t === null) unplaced.push(n.id);
    else target.set(n.id, t);
  }
  if (unplaced.length)
    errors.push(
      `${unplaced.length} pieces are in no part and not listed as not placed, e.g. ${unplaced.slice(0, 5).join(", ")}`
    );
  const viewParent = new Map<string, string>();
  const notPlacedCount = (div.not_placed ?? []).map(() => 0);
  for (const n of byId.values()) {
    const t = target.get(n.id);
    if (!t) continue;
    if (t.startsWith("np:")) {
      notPlacedCount[Number(t.slice(3))]++;
      continue;
    }
    const parentT = n.parent ? target.get(n.parent) : undefined;
    viewParent.set(n.id, direct.has(n.id) || !n.parent || parentT !== t ? t : n.parent);
  }
  for (const p of div.parts) viewParent.set(p.id, p.in ?? ROOT);
  return { target, viewParent, errors, warnings, emptyPatterns, notPlacedCount };
}

export interface ViewNode {
  id: string;
  name: string;
  kind: string;
  parent: string | null;
  division: boolean;
  order: number;
  code: FactNode["code"];
  unresolved: number;
  note?: string;
  usedFor?: string;
  nameBy?: DivisionPart["name_by"];
  helpers?: boolean;
  helpersNote?: string;
  claims?: { kind: string; says: string };
  empty?: string[];
  children: string[];
}

export interface ViewModel {
  system: string;
  commit: string | null;
  builtAt: string | null;
  builtBy: string | null;
  division: string;
  levels: string[];
  nodes: Record<string, ViewNode>;
  lines: FactLine[];
  checkedLines?: FactLine[];
  notShown: { kind: string; rows: number; why: string }[];
  notPlaced: { why: string; pieces: number; lines: number }[];
  gateCheck: string[];
  errors: string[];
  gate: GateEntry[];
  notes: Facts["notes"];
}

export function buildView(
  f: Facts,
  div: Division,
  pieces?: { id: string; parent: string | null }[]
): ViewModel {
  const pl = checkDivision(f, div, pieces);
  const nodes: Record<string, ViewNode> = {};
  nodes[ROOT] = {
    id: ROOT,
    name: div.division,
    kind: "system",
    parent: null,
    division: true,
    order: 0,
    code: null,
    unresolved: 0,
    children: [],
  };
  div.parts.forEach((p, i) => {
    nodes[p.id] = {
      id: p.id,
      name: p.name,
      kind: "part",
      parent: p.in ?? ROOT,
      division: true,
      order: i,
      code: null,
      unresolved: 0,
      note: p.note,
      usedFor: p.used_for,
      nameBy: p.name_by,
      helpers: !!p.helpers,
      helpersNote: p.helpers_note,
      claims: p.claims,
      empty: pl.emptyPatterns.filter((e) => e.part === p.id).map((e) => e.pattern),
      children: [],
    };
  });
  f.nodes.forEach((n, i) => {
    const vp = pl.viewParent.get(n.id);
    if (!vp) return;
    nodes[n.id] = {
      id: n.id,
      name: n.name,
      kind: n.kind,
      parent: vp,
      division: false,
      order: i,
      code: n.code,
      unresolved: n.unresolved,
      children: [],
    };
  });
  for (const v of Object.values(nodes))
    if (v.parent && nodes[v.parent]) nodes[v.parent].children.push(v.id);
  const g = gateLines(f);
  const notPlaced = (div.not_placed ?? []).map((np, i) => ({
    why: np.why,
    pieces: pl.notPlacedCount[i],
    lines: 0,
  }));
  const lines: FactLine[] = [];
  for (const l of g.shown) {
    const a = pl.target.get(l.from),
      b = pl.target.get(l.to);
    const npEnd = [a, b].find((t) => t?.startsWith("np:"));
    if (npEnd) {
      notPlaced[Number(npEnd.slice(3))].lines++;
      continue;
    }
    if (!nodes[l.from] || !nodes[l.to]) continue;
    lines.push(l);
  }
  const notShown = new Map<string, { kind: string; rows: number; why: string }>();
  for (const e of f.gate.filter((x) => !x.passed))
    notShown.set(e.key, { kind: e.key, rows: e.rows, why: e.why });
  for (const h of g.hidden) {
    const k = h.line.gates.join(", ") || h.line.kind;
    if (!notShown.has(k)) notShown.set(k, { kind: k, rows: 0, why: h.why });
  }
  return {
    system: f.system,
    commit: f.commit,
    builtAt: f.builtAt,
    builtBy: f.builtBy,
    division: div.division,
    levels: div.levels ?? [],
    nodes,
    lines,
    checkedLines: g.shown,
    notShown: [...notShown.values()],
    notPlaced,
    gateCheck: g.gateCheck,
    errors: pl.errors,
    gate: f.gate,
    notes: f.notes,
  };
}
