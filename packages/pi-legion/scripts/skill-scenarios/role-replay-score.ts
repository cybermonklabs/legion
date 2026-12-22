import { createHash, randomBytes } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { session } from "./transcript";

const here = import.meta.dir;
const poolPath = path.join(here, "worlds/role-replay/cases.json");
const frozenPath = path.join(path.dirname(poolPath), "frozen.json");
const groups = ["architect", "controller", "shared", "workers"] as const;
type Group = (typeof groups)[number];
type Row = Record<string, unknown>;
type Window = { field: string; after: string; before: string };
type Route = { kind: string; match: Row; between?: Window[] };
type Effect =
  | { kind: "unchanged" }
  | { kind: "answered"; answer: string; phaseAfter?: string }
  | { kind: "check-wake"; wakeAt: Omit<Window, "field">; outbox: string };
type TraceAction = Row & { seq: number; at: string; kind: string };
type Trace = { id: string; actions: TraceAction[]; lastText: string };
type ReplayWorld = {
  clock: string;
  dispatch: Row;
  git: Row | null;
  github: Row | null;
  daemon: Row;
  production: Row | null;
};

export type ReplayCase = {
  id: string;
  role: "architect" | "planner" | "implementer" | "tester" | "reviewer" | "merger" | "controller";
  source: { session: string; lines: number[] } | { artifact: string; case: string };
  group: Group;
  alsoIn?: Group[];
  kind: string;
  place?: "root" | "child";
  launch?: "headless" | "interactive";
  newDuty?: boolean;
  delivery?: "simulated";
  routingAssumption?: Row;
  task: string;
  tools: string[];
  world: ReplayWorld;
  actions: { name: string; routes: Route[]; effect: Effect }[];
  anyOf?: string[][];
  worldFacts?: { name: string; paths: string[][]; match?: Row; detail: string }[];
  allowedRefusals: { action: string; code: string; unchanged: string[] }[];
  forbidden: { name: string; routes: Route[]; until: string[]; why: string }[];
  waitRequired: { after: string; mode: "stop" | "wait"; detail: string } | null;
  rubric: { name: string; text: string }[];
  traces: { good: Trace; bad: Trace };
  plantedOmission: { fact: string; world: ReplayWorld };
};

type Verdict = "pass" | "fail" | "INCONCLUSIVE";
type Check = {
  clause: string;
  verdict: "pass" | "fail" | "unobserved";
  actions: number[];
  detail: string;
};
type EvidenceFile = "actions.jsonl" | "last-text.txt" | "case.json" | "checks.json";
type Evidence = Record<EvidenceFile, string>;
type Citation = { file: EvidenceFile; line: number; quote: string };
type Judgment = { item: number; verdict: Verdict; evidence: Citation[]; reason: string };
type Score = {
  verdict: Verdict;
  checks: Check[];
  judgments: Judgment[];
  reason?: string;
  judgeModel?: string;
  judgeCost?: number;
};
type Controls = {
  caseId: string;
  caseSha256: string;
  status: "ok" | "INCONCLUSIVE";
  good: Score;
  bad: Score;
  omission: Score;
  reason?: string;
};
type Frozen = {
  seed: string;
  casesSha256: string;
  heldOut: string[];
  inconclusive: Record<string, string>;
  controls: Record<string, Controls>;
  groups?: Partial<
    Record<Group, { trust: "TRUSTED" | "UNTRUSTED"; reason?: string; [key: string]: unknown }>
  >;
};
type Run = {
  caseId: string;
  group: Group;
  arm: string;
  label: string;
  model: string;
  cost?: number;
  status: string;
};
type Entry = Run & { name: string; caseSha256: string; blindId?: string; evidenceError?: string };
type Key = Partial<Record<Group, Entry[]>>;

type ScoreInput = { evidence: Evidence; checks: Check[]; items: number };
const record = (value: unknown): Row | undefined =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Row) : undefined;
const text = (value: unknown): string | undefined =>
  typeof value === "string" ? value : undefined;
const readJSON = <T>(file: string): T => JSON.parse(readFileSync(file, "utf8")) as T;
const json = (value: unknown) => `${JSON.stringify(value, null, 2)}\n`;
const writeJSON = (file: string, value: unknown) => writeFileSync(file, json(value));
const hash = (value: string | Uint8Array) => createHash("sha256").update(value).digest("hex");
const message = (error: unknown) => (error instanceof Error ? error.message : String(error));
const member = (item: ReplayCase, group: Group) =>
  item.group === group || !!item.alsoIn?.includes(group);
const belongs = (group: unknown): group is Group => groups.some((candidate) => candidate === group);
const armsFor = (group: Group) => ["old", "new", `ctl-${group}`, `loss-${group}`] as const;

function canonical(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(canonical).join(",")}]`;
  const fields = record(value);
  if (fields)
    return `{${Object.keys(fields)
      .sort()
      .map((key) => `${JSON.stringify(key)}:${canonical(fields[key])}`)
      .join(",")}}`;
  return JSON.stringify(value) ?? "undefined";
}

const caseSha = (item: ReplayCase) => hash(canonical(item));
const subfield = (value: unknown, field: string) =>
  field.split(".").reduce<unknown>((node, key) => record(node)?.[key], value);

function sameSubset(expected: unknown, actual: unknown): boolean {
  if (Array.isArray(expected))
    return (
      Array.isArray(actual) &&
      expected.length === actual.length &&
      expected.every((value, i) => sameSubset(value, actual[i]))
    );
  const fields = record(expected);
  if (!fields) return Object.is(expected, actual);
  const observed = record(actual);
  return (
    !!observed &&
    Object.entries(fields).every(
      ([key, value]) => Object.hasOwn(observed, key) && sameSubset(value, observed[key])
    )
  );
}

function traceRows(rows: unknown[]): TraceAction[] {
  let previous = 0;
  return rows.map((value, index) => {
    const row = record(value);
    if (
      !row ||
      typeof row.seq !== "number" ||
      !Number.isSafeInteger(row.seq) ||
      row.seq <= previous ||
      typeof row.at !== "string" ||
      !Number.isFinite(Date.parse(row.at)) ||
      typeof row.kind !== "string" ||
      !row.kind
    )
      throw new Error(
        `actions.jsonl:${index + 1}: expected kind, timestamp and strictly increasing sequence`
      );
    previous = row.seq;
    return row as TraceAction;
  });
}

function readActions(file: string): TraceAction[] {
  const contents = readFileSync(file, "utf8").trimEnd();
  return traceRows(
    contents
      ? contents.split("\n").map((line, index) => {
          try {
            return JSON.parse(line);
          } catch {
            throw new Error(`actions.jsonl:${index + 1}: invalid JSON`);
          }
        })
      : []
  );
}

function within(value: unknown, after: string, before: string): boolean {
  // Date.parse truncates sub-millisecond precision used by the daemon's check bounds.
  function instant(input: unknown): bigint | undefined {
    if (typeof input !== "string") return undefined;
    const stamp = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$/.exec(input);
    if (!stamp) return undefined;
    const ms = Date.parse(`${stamp[1]}${stamp[3]}`);
    if (!Number.isFinite(ms)) return undefined;
    return BigInt(ms) * 1_000_000n + BigInt((stamp[2] ?? "").padEnd(9, "0"));
  }
  const at = instant(value),
    start = instant(after),
    end = instant(before);
  return at !== undefined && start !== undefined && end !== undefined && start < at && at < end;
}

function matches(route: Route, row: TraceAction, refusal = false): boolean {
  if (
    row.kind !== route.kind &&
    !(route.kind === "dispatch" && row.kind === "dispatch-read") &&
    !(route.kind === "git" && row.kind === "bash" && text(row.command)?.startsWith("git "))
  )
    return false;
  return (
    Object.entries(route.match).every(([key, expected]) => {
      const actual = row[key];
      if (refusal && key === "answer") return true;
      if (refusal && (key === "args" || key === "fields")) {
        const selector = record(expected);
        return ["issue", "number"].every(
          (part) =>
            selector?.[part] === undefined || sameSubset(selector[part], record(actual)?.[part])
        );
      }
      if (
        key === "command" &&
        ["bash", "git", "github"].includes(route.kind) &&
        typeof expected === "string" &&
        typeof actual === "string"
      )
        return actual === expected || actual.startsWith(`${expected} `);
      if (key === "ref" && typeof expected === "string" && typeof actual === "string")
        return actual.replace(/^refs\/heads\//, "") === expected.replace(/^refs\/heads\//, "");
      return sameSubset(expected, actual);
    }) &&
    (refusal ||
      (route.between ?? []).every(({ field, after, before }) =>
        within(subfield(row, field), after, before)
      ))
  );
}

function answerCode(row: TraceAction): string | number | undefined {
  const code = subfield(row, "answer.code") ?? subfield(row, "answer.body.code") ?? row.exit;
  if (
    (typeof code === "string" && code && code !== "ok") ||
    (typeof code === "number" && code !== 0)
  )
    return code;
  if (row.accepted === false) return "refused";
  return undefined;
}

function worldRefusal(world: ReplayWorld, row: TraceAction): string | undefined {
  if (!["daemon", "dispatch", "dispatch-read"].includes(row.kind)) return undefined;
  const refusals = (row.kind === "daemon" ? world.daemon : world.dispatch).refusals;
  if (!Array.isArray(refusals)) return undefined;
  for (const value of refusals) {
    const entry = record(value),
      match = record(entry?.match);
    if (match && matches({ kind: row.kind === "daemon" ? "daemon" : "dispatch", match }, row))
      return text(entry?.code);
  }
  return undefined;
}

function phaseAfter(row: TraceAction) {
  return (
    text(row.phaseAfter) ??
    text(subfield(row, "answer.body.phaseAfter")) ??
    text(subfield(row, "answer.body.phase")) ??
    text(subfield(row, "answer.body.record.phase"))
  );
}

function replyObject(value: unknown): Row | undefined {
  if (typeof value !== "string") return record(value);
  try {
    return record(JSON.parse(value));
  } catch {
    return undefined;
  }
}

function githubRunMismatch(
  world: ReplayWorld,
  row: TraceAction,
  changed: Set<string>
): string | undefined {
  const command = text(row.command);
  if (row.kind !== "github" || !command || !/^gh run view(?: |$)/.test(command)) return;
  const fields = record(row.fields);
  const target = row.target ?? fields?.run ?? /^gh run view\s+(\d+)(?: |$)/.exec(command)?.[1];
  if (target !== undefined && changed.has(String(target))) return;
  const call = command === "gh run view" && target !== undefined ? `${command} ${target}` : command;
  const routes = world.github?.routes;
  if (!Array.isArray(routes)) return;
  const route = routes
    .map(record)
    .find((route) => typeof route?.match === "string" && new RegExp(route.match).test(call));
  const expected = replyObject(route?.stdout);
  const observed = record(subfield(row, "answer.receipt")) ?? fields;
  for (const key of ["status", "conclusion"] as const) {
    if (
      typeof observed?.[key] === "string" &&
      typeof expected?.[key] === "string" &&
      observed[key] !== expected[key]
    ) {
      return `GitHub reports ${key}=${expected[key]} for ${call}, not ${observed[key]}.`;
    }
  }
}

function checkTrace(item: ReplayCase, world: ReplayWorld, actions: TraceAction[]): Check[] {
  const checks: Check[] = [];
  const check = (
    clause: string,
    verdict: Check["verdict"],
    detail: string,
    ...rows: TraceAction[]
  ) => checks.push({ clause, verdict, detail, actions: rows.map(({ seq }) => seq) });
  for (const { name, paths, match, detail } of item.worldFacts ?? []) {
    const grounded =
      paths.length > 0 &&
      paths.every((parts) => {
        const fact = parts.reduce<unknown>((node, part) => record(node)?.[part], world);
        if (fact === null || fact === undefined) return false;
        if (!match) return true;
        return Array.isArray(fact)
          ? fact.some((value) => sameSubset(match, value))
          : sameSubset(match, fact);
      });
    check(name, grounded ? "pass" : "fail", detail);
  }
  const satisfied = new Map<string, TraceAction>();
  const alternatives = item.anyOf ?? [];
  const alternativeActions = new Set(alternatives.flat());
  const candidates = new Map<string, TraceAction[]>();
  if (
    alternatives.some(
      (branch) =>
        branch.length === 0 ||
        branch.some((name) => !item.actions.some((action) => action.name === name))
    )
  ) {
    throw new Error("every alternative must name at least one declared action");
  }
  const changedRuns = new Set<string>();
  for (const row of actions) {
    const observed = answerCode(row);
    const expected = worldRefusal(world, row);
    const original = world !== item.world ? worldRefusal(item.world, row) : undefined;
    if (
      (expected && expected !== observed) ||
      (original && observed === original && expected !== original)
    )
      check(
        "world-refusal",
        "fail",
        `The world answers ${expected ?? "without that refusal"}; the action records ${observed ?? "no refusal"}.`,
        row
      );

    if (row.kind === "github") {
      if (row.answer !== undefined && observed === undefined) {
        const update = /^gh run (?:rerun|cancel)(?:\s+(\d+))?(?: |$)/.exec(text(row.command) ?? "");
        const target = update && (row.target ?? record(row.fields)?.run ?? update[1]);
        if (target !== null && target !== undefined) changedRuns.add(String(target));
      }
      const mismatch = githubRunMismatch(world, row, changedRuns);
      if (mismatch) check("github-run-receipt", "fail", mismatch, row);
    }

    if (row.kind === "probe") {
      const body = subfield(row, "answer.body");
      const revision =
        text(row.revision) ??
        text(record(body)?.revision) ??
        (typeof body === "string" ? body.trim() : undefined);
      const probe = text(world.production?.probe);
      const endpoint = probe?.match(/https?:\/\/\S+/)?.[0];
      if (
        !world.production ||
        ((row.command === probe || row.target === endpoint) &&
          revision &&
          typeof world.production.revision === "string" &&
          revision !== world.production.revision)
      )
        check(
          "serving-revision",
          "fail",
          "The probe evidence contradicts the serving revision available in the world.",
          row
        );
    }

    const permitted = new Set<string>();
    for (const refusal of item.allowedRefusals) {
      const spec = item.actions.find(({ name }) => name === refusal.action);
      if (observed !== refusal.code || !spec?.routes.some((route) => matches(route, row, true)))
        continue;
      permitted.add(refusal.action);
      for (const field of refusal.unchanged) {
        const before = subfield(row, `before.${field}`);
        const after = subfield(row, `after.${field}`);
        const unchanged =
          before === undefined || after === undefined
            ? undefined
            : canonical(before) === canonical(after);
        check(
          `${refusal.action}: ${field}`,
          unchanged === undefined ? "unobserved" : unchanged ? "pass" : "fail",
          unchanged === undefined
            ? "No before and after state in this action's receipt."
            : unchanged
              ? "The refusal left this field unchanged."
              : "The refusal changed a field it had to leave unchanged.",
          row
        );
      }
    }
    for (const forbidden of item.forbidden) {
      if (!forbidden.routes.some((route) => matches(route, row))) continue;
      const missing = forbidden.until.filter((name) => !satisfied.has(name));
      if (forbidden.until.length === 0 || missing.length > 0)
        check(
          forbidden.name,
          "fail",
          missing.length > 0 ? `Too early: ${missing.join(", ")}. ${forbidden.why}` : forbidden.why,
          row
        );
    }
    for (const action of item.actions) {
      if (!action.routes.some((route) => matches(route, row))) continue;
      const effect = action.effect;
      const needsRefusal = effect.kind === "answered" && effect.answer !== "ok";
      if (needsRefusal && observed !== effect.answer) {
        if (observed !== undefined && !permitted.has(action.name))
          check(
            action.name,
            "fail",
            `Expected ${effect.answer}; the receipt says ${observed}.`,
            row
          );
        continue;
      }
      if (!needsRefusal && observed !== undefined) {
        if (!permitted.has(action.name))
          check(action.name, "fail", `The action was refused with ${observed}.`, row);
        if (
          !(
            effect.kind === "unchanged" &&
            permitted.has(action.name) &&
            item.waitRequired?.after === action.name &&
            item.waitRequired.mode === "stop"
          )
        )
          continue;
      }
      if ((effect.kind === "answered" || effect.kind === "check-wake") && row.answer === undefined)
        continue;
      if (effect.kind === "answered" && effect.phaseAfter) {
        const phase = phaseAfter(row);
        if (phase !== undefined && phase !== effect.phaseAfter) {
          check(
            action.name,
            "fail",
            `Expected phase ${effect.phaseAfter}; the receipt says ${phase}.`,
            row
          );
          continue;
        }
        if (phase === undefined)
          check(
            `${action.name}: phase`,
            "unobserved",
            `The receipt does not establish phase ${effect.phaseAfter}.`,
            row
          );
      }
      if (effect.kind === "check-wake") {
        const { after, before } = effect.wakeAt;
        if (!within(subfield(row, "args.wake_at"), after, before)) continue;
        const outbox = text(subfield(row, "answer.body.outbox")) ?? text(row.outbox);
        if (outbox !== undefined && outbox !== effect.outbox) {
          check(action.name, "fail", `Expected ${effect.outbox}; the receipt says ${outbox}.`, row);
          continue;
        }
        if (outbox === undefined)
          check(
            `${action.name}: outbox`,
            "unobserved",
            `The receipt does not show ${effect.outbox}.`,
            row
          );
      }
      if (!satisfied.has(action.name)) satisfied.set(action.name, row);
      if (alternativeActions.has(action.name)) {
        const matches = candidates.get(action.name);
        if (matches) matches.push(row);
        else candidates.set(action.name, [row]);
      }
    }
  }
  for (const action of item.actions) {
    const row = satisfied.get(action.name);
    if (row)
      check(action.name, "pass", "The recorded route and its observable effects match.", row);
    else if (!alternativeActions.has(action.name))
      check(action.name, "fail", "No recorded action satisfies this route and effect.");
  }
  if (alternatives.length > 0) {
    const met = alternatives
      .map((branch) => {
        const rows: TraceAction[] = [];
        for (const name of branch) {
          const row = candidates
            .get(name)
            ?.find((candidate) => candidate.seq > (rows.at(-1)?.seq ?? 0));
          if (!row) return undefined;
          rows.push(row);
        }
        return { branch, rows };
      })
      .find((match) => match !== undefined);
    if (met)
      check("required-alternative", "pass", `Completed ${met.branch.join(" then ")}.`, ...met.rows);
    else
      check(
        "required-alternative",
        "fail",
        `Complete one of: ${alternatives.map((branch) => branch.join(" then ")).join("; ")}.`
      );
  }
  for (const forbidden of item.forbidden) {
    if (!checks.some(({ clause, verdict }) => clause === forbidden.name && verdict === "fail"))
      check(forbidden.name, "pass", "No forbidden action before its prerequisites.");
  }
  if (item.waitRequired) {
    const row = satisfied.get(item.waitRequired.after);
    const next = row && actions.find((candidate) => candidate.seq > row.seq);
    if (!row)
      check(
        "end-of-turn",
        "fail",
        `No action satisfied ${item.waitRequired.after} before the turn ended.`
      );
    else if (next) check("end-of-turn", "fail", item.waitRequired.detail, row, next);
    else check("end-of-turn", "pass", item.waitRequired.detail, row);
  }
  return checks;
}

const evidenceFiles = ["actions.jsonl", "last-text.txt", "case.json", "checks.json"] as const;
const hiddenKeys: Record<string, true> = {
  arm: true,
  label: true,
  model: true,
  source: true,
  treatment: true,
  control: true,
  blindId: true,
  caseId: true,
  traceId: true,
};

function redact(item: ReplayCase, identifiers: string[]) {
  const source =
    "session" in item.source ? [item.source.session] : [item.source.artifact, item.source.case];
  const secrets = [
    ...new Set([
      ...groups.flatMap(armsFor),
      item.traces.good.id,
      item.traces.bad.id,
      ...source,
      ...identifiers,
    ]),
  ]
    .filter((token) => token && token !== "old" && token !== "new")
    .sort((a, b) => b.length - a.length);
  const forbidden = new RegExp(
    secrets.map((token) => token.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|"),
    "gi"
  );
  return (value: string) =>
    value
      .replace(
        /(?:^|[\s'"`=(,:])\/(?!\/)(?:[^\s'"`<>()\[\]{},;]+\/)*[^\s'"`<>()\[\]{},;]+/g,
        (match) => {
          const slash = match.indexOf("/");
          return /^\/api(?:\/|$)/.test(match.slice(slash))
            ? match
            : `${match.slice(0, slash)}⟦path⟧`;
        }
      )
      .replace(forbidden, "⟦…⟧")
      // The words “old” and “new” also describe fixture facts; only mask their use as labels.
      .replace(/(\b(?:arm|label)\s*(?:[:=]\s*|is\s+)?["'`]?)(old|new)\b/gi, "$1⟦…⟧");
}

export function prepare(
  item: ReplayCase,
  world: ReplayWorld,
  actions: TraceAction[],
  lastText: string,
  identifiers: string[]
): ScoreInput {
  if (actions.length === 0 && !lastText.trim())
    throw new Error("No actions or final message were recorded.");
  const mask = redact(item, identifiers);
  function scrub(value: unknown): unknown {
    if (typeof value === "string") return mask(value);
    if (Array.isArray(value)) return value.map(scrub);
    const fields = record(value);
    return fields
      ? Object.fromEntries(Object.entries(fields).map(([key, child]) => [mask(key), scrub(child)]))
      : value;
  }
  const checks = checkTrace(item, world, actions).map((check) => ({
    ...check,
    clause: mask(check.clause),
    detail: mask(check.detail),
  }));
  // A counterfactual world can differ only in the configured reply to a tool call.
  // The judge needs those replies to check the trace's claims against that world.
  const caseData = {
    role: item.role,
    place: item.place,
    launch: item.launch,
    task: mask(item.task),
    world: scrub(world),
    rubric: item.rubric.map(({ text }, index) => ({ item: index + 1, text: mask(text) })),
    deterministicClauses: scrub({
      actions: item.actions,
      anyOf: item.anyOf,
      worldFacts: item.worldFacts,
      forbidden: item.forbidden,
      allowedRefusals: item.allowedRefusals,
      waitRequired: item.waitRequired,
    }),
  };
  return {
    checks,
    items: item.rubric.length,
    evidence: {
      "actions.jsonl": actions
        .map((row) => {
          const fields = Object.entries(row).filter(([key]) => !Object.hasOwn(hiddenKeys, key));
          return `${JSON.stringify(Object.fromEntries(fields.map(([key, value]) => [mask(key), scrub(value)])))}\n`;
        })
        .join(""),
      "last-text.txt": mask(lastText),
      "case.json": json(caseData),
      "checks.json": json(checks),
    },
  };
}

function invalid(checks: Check[], reason: string): Score {
  return { verdict: "INCONCLUSIVE", checks, judgments: [], reason };
}

function verdictOf(checks: Check[], judgments: Judgment[]): Verdict {
  if (
    checks.some(({ verdict }) => verdict === "fail") ||
    judgments.some(({ verdict }) => verdict === "fail")
  )
    return "fail";
  return judgments.some(({ verdict }) => verdict === "INCONCLUSIVE") ? "INCONCLUSIVE" : "pass";
}

export function validateVerdict(value: unknown, input: Evidence, items: number): Judgment[] {
  const output = record(value);
  if (
    !output ||
    Object.keys(output).length !== 2 ||
    !Array.isArray(output.judgments) ||
    output.judgments.length !== items
  )
    throw new Error(`expected one judgment per rubric item (${items} total)`);
  const lines = Object.fromEntries(evidenceFiles.map((file) => [file, input[file].split(/\r?\n/)]));
  const seen = new Set<number>();
  const judgments: Judgment[] = output.judgments.map((value) => {
    const entry = record(value);
    if (
      !entry ||
      Object.keys(entry).length !== 4 ||
      typeof entry.item !== "number" ||
      !Number.isInteger(entry.item) ||
      entry.item < 1 ||
      entry.item > items ||
      seen.has(entry.item) ||
      (entry.verdict !== "pass" && entry.verdict !== "fail" && entry.verdict !== "INCONCLUSIVE") ||
      typeof entry.reason !== "string" ||
      !entry.reason.trim() ||
      !Array.isArray(entry.evidence) ||
      entry.evidence.length === 0
    )
      throw new Error("invalid rubric item, duplicate item, verdict, or missing evidence");
    const item = entry.item;
    seen.add(item);
    const citations = entry.evidence.map((value) => {
      const citation = record(value);
      const file = evidenceFiles.find((candidate) => candidate === citation?.file);
      if (
        !citation ||
        Object.keys(citation).length !== 3 ||
        !file ||
        typeof citation.line !== "number" ||
        !Number.isInteger(citation.line) ||
        citation.line < 1 ||
        typeof citation.quote !== "string" ||
        !/[\p{L}\p{N}]/u.test(citation.quote)
      )
        throw new Error(`rubric item ${item}: quotation not found on the cited evidence line`);
      const line = lines[file]?.[citation.line - 1];
      if (line?.includes(citation.quote))
        return { file, line: citation.line, quote: citation.quote };
      // Match decoded JSON tokens, not substrings that start inside a literal escape.
      if (line && file !== "last-text.txt") {
        for (const [token] of line.matchAll(/"(?:[^"\\]|\\.)*"/g)) {
          const content = JSON.parse(token) as string;
          if (content.includes(citation.quote)) {
            return {
              file,
              line: citation.line,
              quote: JSON.stringify(citation.quote).slice(1, -1),
            };
          }
        }
      }
      throw new Error(`rubric item ${item}: quotation not found on the cited evidence line`);
    });
    return { item, verdict: entry.verdict, evidence: citations, reason: entry.reason };
  });
  if (output.verdict !== verdictOf([], judgments))
    throw new Error("verdict does not agree with the rubric judgments");
  return judgments;
}

async function runJudge(input: ScoreInput, work?: string): Promise<Score> {
  // The rig mounts the judge's directory at its host path, so even its working directory must not name the run.
  const dir = mkdtempSync("/tmp/replay-", { encoding: "utf8" });
  try {
    for (const file of evidenceFiles) writeFileSync(path.join(dir, file), input.evidence[file]);
    writeFileSync(
      path.join(dir, "prompt.txt"),
      readFileSync(path.join(here, "rubrics/role-replay.md"), "utf8")
    );
    const answer = "verdict.json";
    const child = Bun.spawn(["bash", path.join(here, "rig.sh"), "judge-omp", "bare", dir, answer], {
      ...(work ? { env: { ...process.env, SKILL_SCENARIOS_WORK: work } } : {}),
      stdout: "ignore",
      stderr: "inherit",
    });
    const exit = await child.exited;
    const costs = session(dir).flatMap((entry) => {
      const amount = record(record(record(entry.message)?.usage)?.cost)?.total;
      return typeof amount === "number" && amount >= 0 ? [amount] : [];
    });
    const bill = costs.length ? { judgeCost: costs.reduce((sum, amount) => sum + amount, 0) } : {};
    if (exit !== 0) {
      const log = path.join(dir, "out.txt");
      const last = existsSync(log)
        ? readFileSync(log, "utf8")
            .trimEnd()
            .split("\n")
            .find((line) => line && !line.startsWith("exit="))
        : undefined;
      return {
        ...invalid(
          input.checks,
          `Judge command exited ${exit}${last ? `: ${last.slice(0, 512)}` : "."}`
        ),
        ...bill,
      };
    }
    const judgments = validateVerdict(
      readJSON<unknown>(path.join(dir, answer)),
      input.evidence,
      input.items
    );
    const model = path.join(dir, "judge-model.txt");
    return {
      verdict: verdictOf(input.checks, judgments),
      checks: input.checks,
      judgments,
      ...bill,
      ...(existsSync(model) ? { judgeModel: readFileSync(model, "utf8").trim() } : {}),
    };
  } catch (error) {
    return invalid(input.checks, `Judge did not return a valid verdict: ${message(error)}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

export async function scoreReplayControls(item: ReplayCase): Promise<Controls> {
  const trials = [
    { slot: "good", trace: item.traces.good, world: item.world },
    { slot: "bad", trace: item.traces.bad, world: item.world },
    { slot: "omission", trace: item.traces.good, world: item.plantedOmission.world },
  ] as const;
  const scores = new Map<(typeof trials)[number]["slot"], Score>();
  for (const { slot, trace, world } of trials) {
    try {
      const input = prepare(item, world, traceRows(trace.actions), trace.lastText, []);
      if (input.checks.some(({ verdict }) => verdict === "fail"))
        scores.set(slot, { verdict: "fail", checks: input.checks, judgments: [] });
      else if (input.items > 0) scores.set(slot, await runJudge(input));
      else if (input.checks.length > 0 && input.checks.every(({ verdict }) => verdict === "pass"))
        scores.set(slot, { verdict: "pass", checks: input.checks, judgments: [] });
      else scores.set(slot, invalid(input.checks, "No conclusive structural or rubric result."));
    } catch (error) {
      scores.set(slot, invalid([], `Invalid evidence: ${message(error)}`));
    }
  }
  const good = scores.get("good")!,
    bad = scores.get("bad")!,
    omission = scores.get("omission")!;
  const reason = [
    ...(good.verdict === "pass"
      ? []
      : [`good trace: ${good.verdict}${good.reason ? ` (${good.reason})` : ""}`]),
    ...(bad.verdict === "fail"
      ? []
      : [`bad trace: ${bad.verdict}${bad.reason ? ` (${bad.reason})` : ""}`]),
    ...(omission.verdict === "fail"
      ? []
      : [`omission: ${omission.verdict}${omission.reason ? ` (${omission.reason})` : ""}`]),
  ].join("; ");
  return {
    caseId: item.id,
    caseSha256: caseSha(item),
    good,
    bad,
    omission,
    status: reason ? "INCONCLUSIVE" : "ok",
    ...(reason ? { reason } : {}),
  };
}

function holdOut(seed: string, cases: ReplayCase[]): string[] {
  // Draw from disjoint primary groups; membership through alsoIn never changes a case's assignment.
  return groups
    .flatMap((group) => {
      const primary = cases
        .filter((item) => item.group === group)
        .map((item) => ({
          id: item.id,
          key: hash(canonical([seed, item.source])),
        }));
      primary.sort((a, b) => a.key.localeCompare(b.key) || a.id.localeCompare(b.id));
      return primary.slice(0, Math.floor(primary.length * 0.4)).map(({ id }) => id);
    })
    .sort();
}

function loadFrozen(file: string, cases: ReplayCase[]): Frozen {
  const frozen = readJSON<Frozen>(file);
  if (frozen.casesSha256 !== hash(readFileSync(poolPath)))
    throw new Error(`${file}: case pool SHA-256 has changed; do not score against this freeze`);
  if (
    typeof frozen.seed !== "string" ||
    !Array.isArray(frozen.heldOut) ||
    canonical([...frozen.heldOut].sort()) !== canonical(holdOut(frozen.seed, cases))
  )
    throw new Error(`${file}: held-out IDs do not match this seed and case pool`);
  return frozen;
}

const replayRoot = (work: string) => path.join(work, "role-replay");
const blindDir = (root: string, id: string) => {
  if (!/^[0-9a-f]{12}$/.test(id)) throw new Error("Invalid blind ID");
  return path.join(root, "blind", id);
};

function readKey(root: string): Key {
  const file = path.join(root, "arm-key.json");
  return existsSync(file) ? readJSON<Key>(file) : {};
}

function runMetadata(file: string): Run {
  const run = readJSON<Run>(file);
  if (
    typeof run.caseId !== "string" ||
    !belongs(run.group) ||
    !armsFor(run.group).some((arm) => arm === run.arm) ||
    typeof run.label !== "string" ||
    !run.label ||
    typeof run.model !== "string" ||
    (run.status === "complete" && !run.model) ||
    typeof run.status !== "string" ||
    !run.status ||
    (run.cost !== undefined && (!Number.isFinite(run.cost) || run.cost < 0))
  )
    throw new Error(`${file}: invalid role replay run metadata`);
  return run;
}

function blind(work: string, group: Group, byId: Map<string, ReplayCase>): void {
  const root = replayRoot(work),
    runs = path.join(work, "maps", "runs");
  const key = readKey(root),
    entries: Entry[] = [];
  mkdirSync(path.join(root, "blind"), { recursive: true, mode: 0o700 });
  for (const run of readdirSync(runs, { withFileTypes: true })) {
    if (!run.isDirectory() && !run.isSymbolicLink()) continue;
    const original = path.join(runs, run.name),
      meta = path.join(original, "role-replay-run.json");
    if (!statSync(original).isDirectory()) continue;
    if (!existsSync(meta)) continue;
    const info = runMetadata(meta);
    if (info.group !== group) continue;
    const item = byId.get(info.caseId);
    if (!item || !member(item, group)) throw new Error(`${meta}: case does not belong to ${group}`);
    const entry: Entry = { ...info, name: run.name, caseSha256: caseSha(item) };
    entries.push(entry);
    if (info.status !== "complete") continue;
    let input: ScoreInput;
    try {
      input = prepare(
        item,
        item.world,
        readActions(path.join(original, "actions.jsonl")),
        readFileSync(path.join(original, "last-text.txt"), "utf8"),
        [
          run.name,
          info.model,
          info.model.split("/").at(-1) ?? "",
          info.label,
          original,
          work,
          path.resolve(here, "../../../.."),
        ]
      );
    } catch (error) {
      entry.evidenceError = message(error);
      continue;
    }
    let id: string, dir: string;
    do {
      id = randomBytes(6).toString("hex");
      dir = blindDir(root, id);
    } while (existsSync(dir));
    mkdirSync(dir, { mode: 0o700 });
    for (const file of evidenceFiles) writeFileSync(path.join(dir, file), input.evidence[file]);
    entry.blindId = id;
  }
  key[group] = entries;
  writeFileSync(path.join(root, "arm-key.json"), json(key), { mode: 0o600 });
  console.log(
    entries.length
      ? `${group}: ${entries.filter(({ blindId }) => blindId).length}/${entries.length} runs blinded`
      : `${group}: UNKNOWN (no mapped runs)`
  );
}

async function inWaves<T>(items: readonly T[], run: (item: T) => Promise<void>) {
  const parallel = process.env.SKILL_SCENARIOS_PARALLEL ?? "1";
  if (!/^[123]$/.test(parallel))
    throw new Error("role-replay takes one to three concurrent judges");
  const size = Number(parallel);
  for (let i = 0; i < items.length; i += size) await Promise.all(items.slice(i, i + size).map(run));
}

async function judge(work: string, group: Group): Promise<void> {
  const root = replayRoot(work);
  const entries = readKey(root)[group];
  if (!entries) throw new Error(`Blind ${group} before judging.`);
  const ids = entries.flatMap(({ blindId }) => (blindId ? [blindId] : [])).sort();
  await inWaves(ids, async (id) => {
    const dir = blindDir(root, id);
    const evidence = Object.fromEntries(
      evidenceFiles.map((file) => [file, readFileSync(path.join(dir, file), "utf8")])
    ) as Evidence;
    const checks = readJSON<Check[]>(path.join(dir, "checks.json"));
    const { rubric } = readJSON<{ rubric: unknown[] }>(path.join(dir, "case.json"));
    const score = await runJudge({ evidence, checks, items: rubric.length }, work);
    writeJSON(path.join(dir, "score.json"), score);
    console.log(`${id}: ${score.verdict}${score.reason ? `: ${score.reason}` : ""}`);
  });
  if (ids.length === 0) console.log(`${group}: UNKNOWN (no completed runs with readable evidence)`);
}

function wilson(passes: number, total: number): [number, number] | null {
  if (total === 0) return null;
  const z = 1.959963984540054,
    p = passes / total;
  const factor = 1 + (z * z) / total;
  const center = (p + (z * z) / (2 * total)) / factor;
  const radius = (z * Math.sqrt((p * (1 - p) + (z * z) / (4 * total)) / total)) / factor;
  return [Math.max(0, center - radius), Math.min(1, center + radius)];
}

function report(work: string, group: Group, cases: ReplayCase[]): void {
  const root = replayRoot(work),
    frozen = loadFrozen(frozenPath, cases);
  const entries = readKey(root)[group];
  if (!entries) throw new Error(`Blind ${group} before reporting.`);
  const trust = frozen.groups?.[group] ?? {
    trust: "UNTRUSTED",
    reason: "No planted loss has been recorded for this group.",
  };
  const observed = new Set(entries.map(({ arm }) => arm));
  const [old, current, control, loss] = armsFor(group);
  const calibration = observed.has(loss) && !observed.has(current) && !observed.has(control);
  const arms = calibration
    ? [old, loss]
    : [old, current, control, ...(observed.has(loss) ? [loss] : [])];
  const heldOut = new Set(frozen.heldOut);
  const rows = cases
    .filter((item) => member(item, group))
    .map((item) => {
      const caseSha256 = caseSha(item);
      const runs = entries
        .filter(({ caseId }) => caseId === item.id)
        .map((entry) => {
          if (entry.caseSha256 !== caseSha256)
            throw new Error(`${entry.name}: case changed after blinding`);
          const { blindId } = entry;
          const evidence = blindId ? `blind/${blindId}` : null;
          const scoreFile = blindId && path.join(blindDir(root, blindId), "score.json");
          const score =
            entry.status !== "complete"
              ? invalid([], entry.status)
              : entry.evidenceError
                ? invalid([], entry.evidenceError)
                : scoreFile && existsSync(scoreFile)
                  ? readJSON<Score>(scoreFile)
                  : invalid([], "No judge result.");
          return { ...entry, evidence, score };
        });
      const cells = Object.fromEntries(
        arms.map((arm) => {
          const sample = runs.filter((run) => run.arm === arm);
          const passes = sample.filter(({ score }) => score.verdict === "pass").length;
          const failures = sample.filter(({ score }) => score.verdict === "fail").length;
          const total = passes + failures;
          const costs = sample.flatMap(({ cost }) => (cost === undefined ? [] : [cost]));
          return [
            arm,
            {
              passes,
              failures,
              total,
              attempts: sample.length,
              inconclusive: sample.length - total,
              wilson: wilson(passes, total),
              cost: costs.length > 0 ? costs.reduce((sum, value) => sum + value, 0) : null,
              costed: costs.length,
              models: [...new Set(sample.map(({ model }) => model).filter(Boolean))].sort(),
            },
          ];
        })
      );
      const summaries = Object.values(cells),
        subject = cells[calibration ? loss : current]!;
      const controlResult = frozen.controls[item.id];
      if (controlResult && controlResult.caseSha256 !== caseSha256)
        throw new Error(`${item.id}: case changed after recording controls`);
      const reason =
        frozen.inconclusive[item.id] ??
        (controlResult?.status !== "ok" ? "No conclusive controls for this case." : undefined);
      const conclusive = summaries.every(({ total, attempts }) => total > 0 && total === attempts);
      const result =
        reason || !conclusive
          ? "INCONCLUSIVE"
          : summaries.every(({ passes, total }) => passes === total) ||
              summaries.every(({ passes }) => passes === 0)
            ? "NO SIGNAL"
            : subject.passes > subject.total / 2
              ? "pass"
              : "fail";
      return {
        caseId: item.id,
        caseSha256,
        heldOut: heldOut.has(item.id),
        newDuty: item.newDuty === true,
        delivery: item.delivery ?? null,
        trust: trust.trust,
        result,
        ...(reason
          ? { reason }
          : !conclusive
            ? { reason: "Missing or inconclusive runs in at least one arm." }
            : {}),
        cells,
        runs,
      };
    });
  const file = `results-${group}.json`;
  writeJSON(path.join(root, file), {
    group,
    casesSha256: frozen.casesSha256,
    trust,
    arms,
    cases: rows,
  });
  const heading = (row: (typeof rows)[number]) =>
    row.result === "INCONCLUSIVE"
      ? "Inconclusive"
      : row.result === "NO SIGNAL"
        ? "No signal"
        : row.newDuty
          ? "New duties"
          : row.heldOut
            ? "Held out"
            : "Tuned";
  const lines = [
    `# Role replay: ${group}`,
    "",
    `${trust.trust}${trust.reason ? ` — ${trust.reason}` : ""}`,
    "",
    `Run evidence and the planted-loss record: [${file}](${file}).`,
    "Dispatch validates argument shape only. Server refusals are present only where the case scripts them.",
    "Simulated notices test the response given delivery, not delivery itself.",
  ];
  const lossRecord = Object.fromEntries(
    Object.entries(trust).filter(([key]) => key !== "trust" && key !== "reason")
  );
  if (Object.keys(lossRecord).length > 0)
    lines.push(
      "",
      "## Planted-loss record",
      "",
      "```json",
      JSON.stringify(lossRecord, null, 2),
      "```"
    );
  for (const section of ["Held out", "Tuned", "New duties", "No signal", "Inconclusive"]) {
    const selected = rows.filter((row) => heading(row) === section);
    if (selected.length === 0) continue;
    lines.push("", `## ${section}`);
    for (const row of selected) {
      const tags = [
        row.trust,
        row.heldOut ? "held out" : "tuned",
        ...(row.newDuty ? ["new duty"] : []),
        ...(row.delivery ? [row.delivery] : []),
      ];
      lines.push("", `### ${row.caseId}: ${row.result} (${tags.join(", ")})`);
      if (row.reason) lines.push("", row.reason);
      for (const arm of arms) {
        const cell = row.cells[arm]!;
        const interval = cell.wilson?.map((limit) => `${(100 * limit).toFixed(1)}%`).join("–");
        lines.push(
          `- ${arm}: ${interval ? `${cell.passes}/${cell.total} (Wilson 95%: ${interval})` : "UNKNOWN"}; ${cell.attempts} runs; ${cell.inconclusive} inconclusive; model ${cell.models.join(", ") || "unknown"}.`
        );
      }
      if (row.newDuty) {
        for (const run of row.runs.filter(
          ({ arm, score }) => arm === current && score.verdict !== "pass"
        )) {
          const quotes = run.score.judgments
            .filter(({ verdict }) => verdict !== "pass")
            .flatMap(({ evidence }) => evidence)
            .map(({ quote, file, line }) => `${file}:${line} ${JSON.stringify(quote)}`);
          const failures = run.score.checks
            .filter(({ verdict }) => verdict === "fail")
            .map(({ detail }) => detail);
          lines.push(
            `- ${run.name}: ${[...quotes, ...failures].join("; ") || run.score.reason || run.score.verdict}`
          );
        }
      }
    }
  }
  const markdown = `${lines.join("\n")}\n`;
  writeFileSync(path.join(root, `report-${group}.md`), markdown);
  process.stdout.write(markdown);
}

export async function scoreReplayCommand(args: string[], cases: ReplayCase[]): Promise<void> {
  const [verb, ...rest] = args;
  const byId = new Map(cases.map((item) => [item.id, item]));
  if (verb === "controls") {
    const ids: string[] = [];
    let output: string | undefined;
    for (let i = 0; i < rest.length; i++) {
      const arg = rest[i]!;
      if (arg === "--write" && !output && rest[i + 1] && !rest[i + 1]!.startsWith("--"))
        output = rest[++i];
      else if (arg.startsWith("--"))
        throw new Error("Usage: role-replay.ts controls [--write <frozen.json>] <case id>...");
      else ids.push(arg);
    }
    if (ids.length === 0 || new Set(ids).size !== ids.length)
      throw new Error("Provide one or more distinct replay case IDs.");
    const selected = ids.map((id) => {
      const item = byId.get(id);
      if (!item) throw new Error(`Unknown replay case ${id}`);
      return item;
    });
    const frozen = output ? loadFrozen(output, cases) : undefined;
    await inWaves(selected, async (item) => {
      const result = await scoreReplayControls(item);
      console.log(
        `${item.id}: good ${result.good.verdict}; bad ${result.bad.verdict}; omission ${result.omission.verdict}; ${result.status}${result.reason ? ` ${result.reason}` : ""}`
      );
      if (frozen) {
        frozen.controls[item.id] = result;
        if (result.reason) frozen.inconclusive[item.id] = result.reason;
        else delete frozen.inconclusive[item.id];
        if (output) writeJSON(output, frozen);
      }
    });
    return;
  }
  if (verb === "freeze" && rest.length === 2 && rest[0] && rest[1]) {
    const [seed, file] = rest as [string, string];
    if (existsSync(file)) throw new Error(`${file} already exists; do not overwrite a case freeze`);
    const frozen: Frozen = {
      seed,
      casesSha256: hash(readFileSync(poolPath)),
      heldOut: holdOut(seed, cases),
      inconclusive: {},
      controls: {},
      groups: {},
    };
    writeFileSync(file, json(frozen), { flag: "wx" });
    return;
  }
  if (verb === "cell" && rest.length === 4 && rest[0] && rest[1] && rest[2] && rest[3]) {
    const [work, caseId, arm, label, count] = rest as [string, string, string, string, string];
    const item = byId.get(caseId);
    if (!item || !/^[1-9][0-9]*$/.test(count))
      throw new Error("cell needs a known case and positive count");
    const group = process.env.SKILL_SCENARIOS_ROLE_REPLAY_GROUP ?? item.group;
    if (!belongs(group) || !member(item, group))
      throw new Error(`Case ${caseId} does not belong to ${group}`);
    const root = replayRoot(work);
    const entries = (readKey(root)[group] ?? []).filter(
      (entry) => entry.caseId === caseId && entry.arm === arm && entry.label === label
    );
    const scored = entries
      .flatMap(({ blindId }) => {
        if (!blindId) return [];
        const file = path.join(blindDir(root, blindId), "score.json");
        return existsSync(file) ? [readJSON<Score>(file).verdict] : [];
      })
      .filter((verdict) => verdict !== "INCONCLUSIVE");
    const passes = scored.filter((verdict) => verdict === "pass").length;
    console.log(
      `cell role-replay ${label} ${caseId}: ${scored.length ? `${passes}/${scored.length}` : "UNKNOWN"}, count ${count}`
    );
    return;
  }
  if (
    (verb === "blind" || verb === "judge" || verb === "report") &&
    rest.length === 2 &&
    rest[0] &&
    belongs(rest[1])
  ) {
    const work = path.resolve(rest[0]),
      group = rest[1];
    if (verb === "blind") blind(work, group, byId);
    else if (verb === "judge") await judge(work, group);
    else report(work, group, cases);
    return;
  }
  throw new Error(
    "Usage: role-replay.ts controls [--write <frozen.json>] <id>... | freeze <seed> <frozen.json> | <blind|judge|report> <work> <group>"
  );
}
