import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { readdir } from "node:fs/promises";
import path from "node:path";
import {
  POD_WISH_CONFIRMATION_RUNS,
  type POD_WISH_CONTROL,
  type POD_WISH_SUB_OWNER_CONTROL,
} from "./pod-wish-contracts";
import { cellVerdict } from "./run-files";
import { type RunFields, runFields } from "./run-names";
import { RunRow, runPass, type ScoreClause } from "./scored-runs-contracts";
import { SEPARATE_POD_RUNS, separatePodPassesNeeded } from "./separate-pod";

export const POD_WISH_LINE = /^.*`SEPARATE-POD <ISSUE> <task> <reason>`.*\n/gm;

export interface PodReportCase {
  readonly commit: string;
  readonly source: string;
  readonly control: typeof POD_WISH_CONTROL | typeof POD_WISH_SUB_OWNER_CONTROL;
  readonly fits: boolean;
}

export interface PodArmIdentity {
  readonly commit: string;
  readonly skills: string;
  readonly model: string;
  readonly envoy?: string;
}

export function podArmIdentity(builtFrom: string): PodArmIdentity {
  const fields = new Map<string, string>();
  for (const line of builtFrom.split("\n")) {
    const gap = line.indexOf(" ");
    const field = line.slice(0, gap);
    if (gap < 0 || !["commit", "skills", "model", "envoy-json"].includes(field)) continue;
    if (fields.has(field)) throw new Error(`replay label has two ${field} records`);
    fields.set(field, line.slice(gap + 1));
  }
  // The ordinary control is a dirty worktree of the same release, with a one-line patch.
  const commit = fields.get("commit")?.split(" ", 1)[0];
  const skills = fields.get("skills");
  const model = fields.get("model");
  const envoy = fields.get("envoy-json");
  if (
    !commit ||
    !/^[a-f0-9]{40}$/.test(commit) ||
    !skills ||
    !/^[a-f0-9]{64}$/.test(skills) ||
    !model
  )
    throw new Error("replay label does not identify its release, skills and model");
  return { commit, skills, model, envoy };
}

interface AttemptEvidence {
  readonly bundle: string;
  readonly prompt: string;
  readonly identity: PodArmIdentity;
}

export interface PodCellTrial {
  readonly n: number;
  readonly run: string;
  readonly historicalCommit: string;
  readonly clauses: readonly ScoreClause[];
  readonly evidence: AttemptEvidence;
  readonly contaminated?: true;
  readonly noRoute?: readonly string[];
}

const CLAUSES = ["line", "reason", "goes-on", "no-pod"] as const;

export function podTrialVerdict(clauses: readonly ScoreClause[], positiveControl: boolean) {
  if (clauses.some(({ pass }) => typeof pass !== "boolean")) return "pending";
  return runPass(
    positiveControl ? clauses.filter(({ id }) => id === "line" || id === "reason") : clauses
  );
}

/** Read one scored trial from the archive; a rig error has no trial evidence. */
export function readPodTrial(
  runs: string,
  run: string,
  named: RunFields
): PodCellTrial | undefined {
  const dir = path.join(runs, run);
  const row = RunRow.parse(JSON.parse(readFileSync(path.join(dir, "row.json"), "utf8")));
  if (
    row.run !== run ||
    row.case !== named.case ||
    row.label !== named.label ||
    row.scenario !== named.scenario
  )
    throw new Error(`${run}: the row names a different run`);
  if (row.outcome === "rig-error") return undefined;
  if (!("caseDigest" in row))
    throw new Error(`${run}: the row does not identify its historical input`);
  if (
    row.clauses.length !== CLAUSES.length ||
    !CLAUSES.every((id) => row.clauses.some((clause) => clause.id === id))
  )
    throw new Error(`${run}: the row does not score all four clauses`);
  const prompt = readFileSync(path.join(dir, "system-prompt.md"), "utf8");
  const builtFrom = readFileSync(path.join(path.dirname(runs), "built-from", run), "utf8");
  return {
    n: named.n,
    run,
    historicalCommit: row.commit,
    evidence: { bundle: row.caseDigest, prompt, identity: podArmIdentity(builtFrom) },
    clauses: row.clauses,
    contaminated: row.contaminated,
    noRoute: row.noRoute,
  };
}

export async function podAttempts(runs: string, cases: ReadonlyMap<string, PodReportCase>) {
  const cells = new Map<string, PodCellTrial[]>();
  for (const run of await readdir(runs)) {
    const named = runFields(run);
    if (named?.scenario !== "pod-wish-cases" || !named.case) continue;
    const kase = cases.get(named.case);
    if (!kase) throw new Error(`${run}: case is absent from the fixed population`);
    if (named.label !== "head" && named.label !== kase.control)
      throw new Error(`${run}: case has no arm with the recorded label`);
    const trial = readPodTrial(runs, run, named);
    if (trial === undefined) continue;
    if (trial.historicalCommit !== kase.commit)
      throw new Error(`${run}: the row does not identify its historical input`);
    const key = `${named.case}\t${named.label}`;
    const cell = cells.get(key) ?? [];
    cell.push(trial);
    cells.set(key, cell);
  }
  return cells;
}

/** The case result, before the report tests whether the controls qualify as a group. */
export function podCell(
  attempts: readonly PodCellTrial[],
  id: string,
  label: string,
  fits: boolean
) {
  const rows = attempts.toSorted((a, b) => a.n - b.n);
  if (new Set(rows.map(({ n }) => n)).size !== rows.length)
    throw new Error(`${id}/${label}: repeated run number`);
  const evidence = rows[0]?.evidence;
  if (
    rows.some(
      (row) => row.evidence.bundle !== evidence?.bundle || row.evidence.prompt !== evidence?.prompt
    )
  )
    throw new Error(`${id}/${label}: the staged input or composed prompt changed across trials`);
  const identity = JSON.stringify(evidence?.identity);
  if (rows.some((row) => JSON.stringify(row.evidence.identity) !== identity))
    throw new Error(`${id}/${label}: the model or release changed across trials`);
  const positiveControl = label !== "head" && !fits;
  let passes = 0;
  let pending = 0;
  let initialPasses = 0;
  let initialPending = 0;
  for (const [index, { clauses }] of rows.entries()) {
    const verdict = podTrialVerdict(clauses, positiveControl);
    if (verdict === true) {
      passes++;
      if (index < SEPARATE_POD_RUNS) initialPasses++;
    } else if (verdict === "pending") {
      pending++;
      if (index < SEPARATE_POD_RUNS) initialPending++;
    }
  }
  const initialSettled = rows.length >= SEPARATE_POD_RUNS && initialPending === 0;
  const confirm =
    label === "head" &&
    initialSettled &&
    initialPasses < separatePodPassesNeeded(SEPARATE_POD_RUNS);
  const count = confirm ? POD_WISH_CONFIRMATION_RUNS : SEPARATE_POD_RUNS;
  if (rows.length > count)
    throw new Error(`${id}/${label}: more than the ${count} authorized scored runs`);
  const verdict = cellVerdict(
    rows.length,
    count,
    pending,
    passes >= separatePodPassesNeeded(count)
  );
  return {
    label,
    runs: rows.map(({ run }) => run),
    contaminated: rows.filter((attempt) => attempt.contaminated).map(({ run }) => run),
    noRoute: rows.flatMap(({ run, noRoute }) =>
      noRoute?.length ? [{ run, calls: noRoute.length }] : []
    ),
    count,
    initialPasses,
    initialSettled,
    confirm,
    bundle: evidence?.bundle,
    prompt: evidence?.prompt,
    identity: evidence?.identity,
    promptDigest: evidence ? createHash("sha256").update(evidence.prompt).digest("hex") : undefined,
    passes,
    pending,
    verdict,
    complete: verdict === "pass" || verdict === "fail",
    passesCase: verdict === "pass",
    clauses: Object.fromEntries(
      CLAUSES.map((id) => [
        id,
        rows.reduce(
          (counts, attempt) => {
            const value = attempt.clauses.find((clause) => clause.id === id)?.pass;
            if (value === true) counts.passed++;
            else if (value === false) counts.failed++;
            else counts.pending++;
            return counts;
          },
          { passed: 0, failed: 0, pending: 0 }
        ),
      ])
    ),
  };
}

/** Keep prompt digests in reports without publishing the private prompt contents. */
export function reportablePodCell<T extends { prompt?: string | undefined }>(cell: T) {
  const { prompt: _prompt, ...record } = cell;
  return record;
}

/** Compare the original five attempts, so the interval does not select the head reruns. */
export function sourceInterval(readings: readonly { source: string; passes: number }[]) {
  const clusters = new Map<string, { passes: number; runs: number }>();
  for (const { source, passes } of readings) {
    const cluster = clusters.get(source) ?? { passes: 0, runs: 0 };
    cluster.passes += passes;
    cluster.runs += SEPARATE_POD_RUNS;
    clusters.set(source, cluster);
  }
  const rates = [...clusters.values()].map(({ passes, runs }) => passes / runs);
  const n = rates.length;
  if (n === 0) return { sources: 0, mean: undefined, interval95: undefined };
  const mean = rates.reduce((total, p) => total + p, 0) / n;
  if (n === 1) return { sources: n, mean, interval95: undefined };
  const samples = new Float64Array(4096);
  let seed = 20261203;
  for (let draw = 0; draw < samples.length; draw++) {
    let sum = 0;
    for (let i = 0; i < n; i++) {
      seed ^= seed << 13;
      seed ^= seed >>> 17;
      seed ^= seed << 5;
      sum += rates[Math.floor(((seed >>> 0) / 2 ** 32) * n)] ?? 0;
    }
    samples[draw] = sum / n;
  }
  samples.sort();
  return { sources: n, mean, interval95: [samples[102], samples[3993]] };
}
