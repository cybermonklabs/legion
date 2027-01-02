import {
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { z } from "zod";
import {
  CONTROLLER_P0_CONTROL,
  CONTROLLER_P0_COUNT,
  CONTROLLER_P0_STAGE,
  scoreControllerP0,
} from "./controller-p0";
import {
  type CommandLogCall,
  controllerP0Intake,
  type TranscriptCall,
} from "./controller-p0-intake";
import {
  boundClause,
  byNumber,
  cellVerdict,
  heldToBound,
  jsonLines,
  listed,
  parseAt,
  reachOf,
  readJson,
  requiredRunFile,
} from "./run-files";
import { runFields } from "./run-names/run-names";
import {
  CellLine,
  ControllerP0Captured,
  ControllerP0Fixture,
  ControllerP0Judgment,
  DispatchWriteLine,
  EnvoySentLine,
  FAMILIES,
  PodCallLine,
  RunRow,
  Score,
  type ScoredRow,
} from "./scored-runs-contracts";
import type { SessionEntry } from "./transcript";

export function runEvidenceDir(dir: string): string {
  const run = realpathSync(dir);
  const id = path.basename(run);
  const parent = path.dirname(run);
  if (path.basename(parent) !== "runs" || !/^[0-9a-f]{16}$/.test(id)) return dir;
  const logs = path.join(path.dirname(parent), "run-logs", id);
  return statSync(logs, { throwIfNoEntry: false })?.isDirectory() ? logs : dir;
}

export function transcriptModels(entries: SessionEntry[]): string[] {
  const models = new Set<string>();
  for (const entry of entries) {
    if (entry.type === "model_change" && typeof entry.model === "string" && entry.model !== "")
      models.add(entry.model);
    const message = entry.message;
    if (
      message?.role === "assistant" &&
      typeof message.provider === "string" &&
      typeof message.model === "string" &&
      message.provider !== "" &&
      message.model !== ""
    )
      models.add(`${message.provider}/${message.model}`);
  }
  return [...models];
}

export function modelProblem(dir: string, entries: SessionEntry[]): string | undefined {
  const named = path.resolve(dir);
  const file = path.join(path.dirname(path.dirname(named)), "built-from", path.basename(named));
  if (!existsSync(file)) return "it has no built-from, so its label's model line cannot be read";
  const lines = readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("model "));
  if (lines.length === 0)
    return "its label's built-from names no model line, so the run's model cannot be checked";
  if (lines.length > 1)
    return `its label's built-from names ${lines.length} model lines, so the run's model cannot be checked: ${listed(lines)}`;
  const want = (lines[0] ?? "").slice("model ".length).trim();
  const models = transcriptModels(entries);
  if (models.length === 0)
    return `its transcript names no model, so it cannot be held to its label's ${want}`;
  if (models.length > 1)
    return `its transcript names ${models.length} models, ${listed(models)}: a scored run runs on its label's model alone`;
  if (models[0] !== want)
    return `its transcript names the model ${models[0]}, and its label's built-from names ${want}`;
  return undefined;
}

export const WRITTEN_TEXT: ReadonlySet<string> = new Set([
  "content",
  "input",
  "ops",
  "body",
  "text",
  "new_string",
  "old_string",
]);
function controllerRecord<T>(dir: string, file: string, schema: z.ZodType<T>): T {
  const full = requiredRunFile(dir, file);
  return parseAt(file, () => schema.parse(JSON.parse(readFileSync(full, "utf8"))));
}

export function scoreControllerP0Run(
  dir: string,
  run: string,
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[]
): Score {
  const envoyFile = "envoy-sent.jsonl";
  const sent = existsSync(path.join(dir, envoyFile))
    ? jsonLines(dir, envoyFile, EnvoySentLine, true)
    : [];
  const fixture = controllerRecord(dir, "fixture.json", ControllerP0Fixture);
  const captured = controllerRecord(dir, "captured.json", ControllerP0Captured);
  if (!isDeepStrictEqual(captured.fixture, fixture))
    throw new Error("captured.json was read from a different fixture than fixture.json");
  const writes = jsonLines(dir, "dispatch-writes.jsonl", DispatchWriteLine, true);
  const podFile = "pod-calls.jsonl";
  const podCalls = existsSync(path.join(dir, podFile))
    ? jsonLines(dir, podFile, PodCallLine, true)
    : [];
  const judgment = existsSync(path.join(dir, "judgment.json"))
    ? controllerRecord(dir, "judgment.json", ControllerP0Judgment)
    : undefined;
  const exit = readFileSync(path.join(dir, "out.txt"), "utf8").trimEnd().split("\n").at(-1);
  if (exit !== "exit=0" && exit !== "exit=bound")
    throw new Error(`out.txt ends with ${JSON.stringify(exit)}, not exit=0 or exit=bound`);
  const bound = boundClause(dir, exit === "exit=0");
  const { clauses, input } = scoreControllerP0(run, {
    ...controllerP0Intake(calls, standInCalls, sent, podCalls),
    captured,
    writes,
    judgment,
  });
  clauses.push(bound);
  const score = Score.parse({ run, clauses, reported: [], reach: reachOf(dir, run) });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (input === undefined) rmSync(inputFile, { force: true });
  else writeFileSync(inputFile, input);
  return score;
}

interface CellGroup {
  label: string;
  cell: string;
  count: number;
  control: { id: string; fewerThan: number; perCase: number } | undefined;
  needs?: CellNeeds;
  rows: { n: number; row: RunRow }[];
}

type CellNeeds = { atLeast: number } | { fewerThan: number };

function fillsCellQuota(row: RunRow, control: boolean): row is ScoredRow {
  return row.outcome === "scored" && (!control || !heldToBound(row));
}

function scoredOf(group: CellGroup): ScoredRow[] {
  const isControl = group.control !== undefined;
  const scored = [...group.rows]
    .sort(byNumber)
    .flatMap(({ row }) => (fillsCellQuota(row, isControl) ? [row] : []));
  if (group.control === undefined) return scored.slice(0, group.count);
  const { perCase } = group.control;
  const taken = new Map<string, number>();
  return scored.filter((row) => {
    const n = taken.get(row.case) ?? 0;
    if (n >= perCase) return false;
    taken.set(row.case, n + 1);
    return true;
  });
}

function cellLine(scenario: string, group: CellGroup, scored = scoredOf(group)): CellLine {
  const verdicts = scored.map((row) => {
    if (group.control === undefined) return row.pass;
    const counted = row.clauses.find((clause) => clause.id === group.control?.id);
    if (counted === undefined)
      throw new Error(`${row.run} holds no clause ${group.control.id}, which its control counts`);
    return counted.pass;
  });
  const passes = verdicts.filter((verdict) => verdict === true).length;
  const pending = verdicts.filter((verdict) => verdict === "pending").length;
  const holds = meetsRule(group, passes);
  return CellLine.parse({
    scenario,
    label: group.label,
    cell: group.cell,
    count: group.count,
    scored: scored.length,
    passes,
    pending,
    verdict: cellVerdict(scored.length, group.count, pending, holds),
  });
}

function meetsRule(group: CellGroup, passes: number): boolean {
  if (group.control !== undefined) return passes < group.control.fewerThan;
  if (group.needs === undefined) return passes === group.count;
  return "atLeast" in group.needs ? passes >= group.needs.atLeast : passes < group.needs.fewerThan;
}

function controllerCells(
  dir: string,
  counts?: Record<string, number>,
  only?: { label: string; family: string }
): CellGroup[] {
  const groups = new Map<string, CellGroup>();
  for (const name of existsSync(dir) ? readdirSync(dir).sort() : []) {
    const named = runFields(name);
    if (named?.scenario !== "controller-p0" || named.case === undefined) continue;
    const { label, case: family, n } = named;
    if (only !== undefined && (label !== only.label || family !== only.family)) continue;
    const runDir = path.join(dir, name);
    if (!existsSync(path.join(runDir, "row.json"))) {
      if (only === undefined) console.error(`${name}: no row.json, so it is in no cell`);
      continue;
    }
    const row = RunRow.parse(readJson(runDir, "row.json"));
    if (
      row.run !== name ||
      row.scenario !== "controller-p0" ||
      row.label !== label ||
      row.case !== family
    )
      throw new Error(
        `${name}: row.json names ${row.run}, scenario ${row.scenario}, label ${row.label} and case ${row.case}`
      );
    const key = `${label}\t${family}`;
    let group = groups.get(key);
    if (group === undefined) {
      const count = counts?.[key] ?? CONTROLLER_P0_COUNT;
      const { id, fewerThan } = CONTROLLER_P0_CONTROL;
      group = {
        label,
        cell: family,
        count,
        control:
          label === CONTROLLER_P0_CONTROL.label ? { id, fewerThan, perCase: count } : undefined,
        rows: [],
      };
      groups.set(key, group);
    }
    group.rows.push({ n, row });
  }
  return [...groups.entries()].sort(([a], [b]) => (a < b ? -1 : 1)).map(([, group]) => group);
}

export function controllerQuota(
  runsDir: string,
  only?: { label: string; family: string }
): { label: string; family: string; scored: number }[] {
  return controllerCells(runsDir, undefined, only).map(({ label, cell: family, control, rows }) => {
    let scored = 0;
    for (const { row } of rows) if (fillsCellQuota(row, control !== undefined)) scored += 1;
    return { label, family, scored };
  });
}

export function controllerP0CaseCell(
  runsDir: string,
  stage: string,
  label: string,
  family: string,
  count: number
): string {
  if (stage !== CONTROLLER_P0_STAGE)
    throw new Error(`controller-p0's stage is ${CONTROLLER_P0_STAGE}, not ${stage}`);
  if (!FAMILIES.some((known) => known === family))
    throw new Error(`${family} is no case of controller-p0: a case is ${FAMILIES.join(" or ")}`);
  const head = `cell controller-p0 ${label} ${family}`;
  const [group] = controllerCells(runsDir, { [`${label}\t${family}`]: count }, { label, family });
  if (group === undefined) return `${head}: no run holds a row.json, so the cell is UNKNOWN`;
  const scored = scoredOf(group);
  const line = cellLine("controller-p0", group, scored);
  const errors = group.rows.filter(({ row }) => row.outcome === "rig-error").length;
  const held =
    group.control === undefined
      ? 0
      : group.rows.filter(({ row }) => row.outcome === "scored" && heldToBound(row)).length;
  const bound = held === 0 ? "" : `, ${held} held to their bound and not counted`;
  const rule =
    group.control === undefined
      ? `runs passed ${line.passes} of ${line.scored}`
      : `it passes when fewer than ${group.control.fewerThan} pass ${group.control.id}`;
  return `${head}: ${group.rows.length} runs, ${line.scored} scored, ${errors} rig errors${bound}, count ${count}; each clause: ${clauseTallies(scored)}; ${rule}; verdict ${line.verdict}`;
}

export function controllerP0Cells(runsDir: string, counts?: Record<string, number>): CellLine[] {
  return controllerCells(runsDir, counts).map((group) => cellLine("controller-p0", group));
}

function clauseTallies(scored: readonly ScoredRow[]): string {
  const tallies = new Map<string, { passes: number; pending: number; of: number }>();
  for (const row of scored)
    for (const clause of row.clauses) {
      const tally = tallies.get(clause.id) ?? { passes: 0, pending: 0, of: 0 };
      tally.of += 1;
      if (clause.pass === true) tally.passes += 1;
      if (clause.pass === "pending") tally.pending += 1;
      tallies.set(clause.id, tally);
    }
  return [...tallies]
    .map(
      ([id, tally]) =>
        `${id} ${tally.passes} of ${tally.of}${tally.pending > 0 ? ` (${tally.pending} pending)` : ""}`
    )
    .join(", ");
}
