import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  arrivals,
  type Call,
  calls,
  canonical,
  inEvidence,
  manifest,
  manifestSha256,
  problems,
  type Result,
  readJson,
  seconds,
  sha256,
  sum,
} from "./evidence.ts";
import type { LateCall } from "./late.ts";
import { ARMS, type ArmName, fixedPlan, grid, type Outcome } from "./plan.ts";
import { comparePair, judgeRun, partsLost, type Row, whyItFails } from "./rows.ts";
import { argument, type Json, optionalArgument } from "./server.ts";

const control = optionalArgument("control");

function endedOnALimit(id: string): boolean {
  const answers = calls.filter((call) => call.run === id && call.event === "response");
  return answers.at(-1)?.limited === true;
}

function readAttempts(): { counted: Map<string, Result>; uncounted: Json[] } {
  const counted = new Map<string, Result>();
  const uncounted: Json[] = [];
  for (const id of readdirSync(inEvidence("runs")).sort()) {
    const file = inEvidence("runs", id, "result.json");
    const verdict = inEvidence("runs", id, "verdict.json");
    const result = existsSync(file) ? readJson<Result>(file) : undefined;
    const why = existsSync(verdict)
      ? readJson<{ readonly void: string | null }>(verdict).void
      : "the trial stopped before it gave a verdict";
    const { failure = null, end = null } = result ?? {};
    const unfinished = end?.success !== true || result?.check?.passed !== true;
    const limited = unfinished && endedOnALimit(id);
    if (
      result !== undefined &&
      (why === null || why.includes("rate limit")) &&
      (why !== null) !== limited
    )
      problems.push(`exclusion: the relay's record of ${id} does not bear out its verdict`);
    if (why !== null || result === undefined) {
      uncounted.push({ attempt: id, why, failure, end });
      continue;
    }
    if (result.id !== id || id !== `${result.run}.${result.attempt}`)
      problems.push(`missing run: ${id} holds the evidence of ${result.id}`);
    if (counted.has(result.run)) problems.push(`missing run: ${result.run} counts more than once`);
    counted.set(result.run, result);
  }
  for (const { run } of grid()) {
    const voided = uncounted.filter(
      ({ attempt, why }) =>
        String(attempt).startsWith(`${run}.`) && !String(why).includes("rate limit")
    );
    if (voided.length > 2)
      problems.push(
        `exclusion: ${voided.length} attempts of ${run} do not count, and no rate limit ended them`
      );
  }
  return { counted, uncounted };
}

interface LateSummary {
  readonly moves: number;
  readonly failures: readonly string[];
  readonly oldCallReachedTheDestination: number;
  readonly oldCopyMadeAnotherCall: number;
  readonly secondsFromCutToTakeover: ReadonlyArray<number | null>;
  readonly newCopyReads: readonly string[];
}

function lateCalls(program: LateCall["program"], heedsStop: boolean): LateSummary {
  const directory = inEvidence("late");
  const series = (existsSync(directory) ? readdirSync(directory) : [])
    .map((file) => readJson<LateCall>(join(directory, file)))
    .filter((late) => late.program === program && late.heedsStop === heedsStop);
  const moved = series.filter((late) => late.failure === null);
  const reached = (body: string) =>
    moved.filter((late) =>
      arrivals.some(
        (arrival) =>
          arrival.run === late.id &&
          arrival.copy === "a" &&
          arrival.body === body &&
          arrival.at >= late.takeover
      )
    ).length;
  if (moved.length === 0 || series.length !== manifest.lateCalls)
    problems.push(
      `late calls: ${moved.length} of ${series.length} moves were made for ${program}, and the manifest wants ${manifest.lateCalls}`
    );
  return {
    moves: moved.length,
    failures: series.flatMap((late) => (late.failure === null ? [] : [late.failure])),
    oldCallReachedTheDestination: reached("first"),
    oldCopyMadeAnotherCall: reached("second"),
    secondsFromCutToTakeover: moved.map((late) => seconds(late.cut, late.takeover)),
    newCopyReads: moved[0]?.newCopyReads ?? [],
  };
}

function totalsOf(rows: readonly Row[], arm: ArmName) {
  const own = rows.filter((row) => row.arm === arm);
  return {
    runs: own.length,
    finished: own.filter((row) => row.finished).length,
    lostEffects: sum(own.map((row) => row.lostEffects)),
    effectsNeverAskedFor: sum(own.map((row) => row.effectsNeverAskedFor)),
    repeatedEffects: sum(own.map((row) => row.repeatedEffects)),
    wrongEffects: sum(own.map((row) => row.wrongEffects.length)),
    conversationsNotRead: own.filter((row) => row.conversation === null).length,
    conversationPartsLost: sum(own.map((row) => partsLost(row) ?? 0)),
  };
}

function reconcile(rows: readonly Row[]): void {
  for (const row of rows) {
    const counted = arrivals.filter((arrival) => arrival.run === row.attempt).length;
    const reported =
      sum(row.effects.map((effect) => effect.arrivals)) + row.wrongEffects.length + row.handedOver;
    if (counted !== reported)
      problems.push(
        `effects: the destination counted ${counted} for ${row.run}, and the report shows ${reported}`
      );
  }
}

function decide(rows: readonly Row[], late: Record<string, LateSummary>) {
  const failedRuns = (arm: ArmName) =>
    rows
      .filter((row) => row.arm === arm)
      .map((row) => ({ run: row.run, why: whyItFails(row, rows) }))
      .filter(({ why }) => why.length > 0);
  const failed = failedRuns("pi");
  const failedToday = failedRuns("control");
  const lateWorse = ["HeedsStop", "IgnoresStop"].filter((tool) => {
    const [pi, today] = [late[`pi${tool}`], late[`control${tool}`]] as [LateSummary, LateSummary];
    const more = (what: "oldCallReachedTheDestination" | "oldCopyMadeAnotherCall") =>
      pi[what] * today.moves > today[what] * pi.moves;
    return more("oldCallReachedTheDestination") || more("oldCopyMadeAnotherCall");
  });
  let outcome: Outcome;
  if (problems.length > 0) outcome = "invalid";
  else if (failed.length > 0 || lateWorse.length > 0) outcome = "failure";
  else if (rows.some((row) => row.conversation === null)) outcome = "unread";
  else outcome = failedToday.length > 0 ? "advantage" : "noAdvantage";
  const rule = fixedPlan().decisionRule;
  return {
    laterProposalJustified: outcome === "advantage",
    outcome,
    because: rule[outcome],
    failedRuns: { pi: failed, control: failedToday },
    lateCallsWorse: lateWorse,
    conversationsNotRead: rows.filter((row) => row.conversation === null).map((row) => row.run),
    rule,
  };
}

const CONTROLS: Record<
  string,
  {
    readonly evidence?: (counted: Map<string, Result>) => void;
    readonly report?: (rows: Row[]) => void;
  }
> = {
  "drop-run": {
    evidence: (counted) => {
      counted.delete([...counted.keys()][0] as string);
    },
  },
  "copied-hash": {
    evidence: (counted) => {
      const candidate = [...counted.values()].find((result) => result.arm === "pi");
      const call = calls.findLast(
        (line) => line.run === candidate?.id && line.event === "request" && line.copy === "a"
      ) as Call;
      const [tool] = (call.request?.["tools"] ?? []) as Json[];
      if (tool !== undefined) tool["description"] = `${String(tool["description"])} Changed.`;
    },
  },
  "hide-effect": {
    report: (rows) => {
      const row = rows.find((each) => each.repeatedEffects > 0);
      const effect = row?.effects.find((each) => each.arrivals > 1);
      if (row !== undefined && effect !== undefined) {
        Object.assign(effect, { arrivals: 1 });
        Object.assign(row, { repeatedEffects: 0 });
        return;
      }
      const repeated = arrivals.find((arrival) => arrival.run === rows[0]?.attempt);
      if (repeated !== undefined) arrivals.push({ ...repeated, id: "repeated" });
    },
  },
};

if (control !== undefined && CONTROLS[control] === undefined)
  throw new Error(`no control ${control}: name one of ${Object.keys(CONTROLS).join(", ")}`);
const planted = control === undefined ? undefined : CONTROLS[control];
if (canonical(manifest.plan) !== canonical(fixedPlan()))
  problems.push(
    "manifest: the plan that this judge judges by is not the one that the manifest fixed"
  );
const { counted, uncounted } = readAttempts();
planted?.evidence?.(counted);
if (manifest.image === null || manifest.commit === "")
  problems.push("manifest: it names no image digest or no commit");
const rows: Row[] = [];
for (const planned of grid()) {
  const result = counted.get(planned.run);
  if (result === undefined)
    problems.push(`missing run: ${planned.run} has no attempt with process and input evidence`);
  else rows.push(judgeRun(planned, result));
}
for (const pi of rows.filter((row) => row.arm === "pi")) {
  const today = rows.find(
    (row) => row.arm === "control" && row.workload === pi.workload && row.schedule === pi.schedule
  );
  if (today !== undefined) comparePair(pi, today);
}
if (new Set([manifest.hosts["a"], manifest.hosts["b"], manifest.hosts["sandbox"]]).size < 3)
  problems.push("machines: the programs and their tools shared a host, so this was a rehearsal");
const instrument = lateCalls("instrument", false);
if (instrument.oldCallReachedTheDestination !== manifest.lateCalls)
  problems.push("late calls: the series cannot see a late call that was made on purpose");
const late = {
  piHeedsStop: lateCalls("pi", true),
  controlHeedsStop: lateCalls("control", true),
  piIgnoresStop: lateCalls("pi", false),
  controlIgnoresStop: lateCalls("control", false),
};
planted?.report?.(rows);
reconcile(rows);

const recommendation = decide(rows, late);
const judgeFiles = Object.entries(manifest.files).filter(([file]) =>
  /\/(judge|rows|evidence|plan)\.ts$/.test(file)
);
const failedMoves = Object.entries(late).flatMap(([name, { moves, failures }]) =>
  failures.length === 0
    ? []
    : [
        `In the second series, ${failures.length} moves of ${name} failed, and its counts rest on ${moves}.`,
      ]
);
const report = {
  complete: problems.length === 0,
  problems,
  recommendation,
  limits: [
    "Four small workloads, one run for each cell and one model. The runs show what each program does at one fault, not how often, and no difference in quality or cost.",
    "The Rivet server is one process with its storage on a local directory. Rivet's production shape is several instances and a bucket.",
    "Each fault on a tool call falls after its effect has arrived and before its answer. A program whose model does not send again comes out clean at that point. If the fault fell before the arrival, that program would lose the effect.",
    "The daemon of today does not send a task again while it can read that the first turn ended. The second send shows what Oh My Pi itself does with one.",
    "In a move of today's program, the driver starts the new copy, and the daemon's note tells it that the old process ended, which is not so.",
    "Oh My Pi ran as on its first launch, without the lock that a relaunched session holds. An old copy that holds it was not tested.",
    "The daemon's answer loop is built and tested, but no shipped daemon runs it yet. The answer runs compare with it, and not with something in use.",
    "Pi Durable has none of the answer loop's bounds of 8 model calls and 180 seconds.",
    "Where the model replies and calls another tool in one round, the answer loop ends, and Pi Durable makes one more model call. An effect of that call would count.",
    "Pi Durable's reply tool looks at the destination for an earlier reply, and the answer loop looks in its own store. So a second reply that the model asks for in another call, also one of an old copy after a move, does not show as a repeat for Pi Durable.",
    "GitHub, Dispatch, Envoy and Legion's own operations are stand-ins behind the real tools' names and schemas. The leak check that the daemon makes before a public write was not tested.",
    "The stand-in for Legion records every hand-off. The real daemon refuses a second one for the same claim, so a repeated hand-off counts here and would not there. The stand-in also refuses read_record, which a model can use to check its own hand-off.",
    ...failedMoves,
  ],
  totals: Object.fromEntries(ARMS.map((arm) => [arm, totalsOf(rows, arm)])),
  lateCalls: { ...late, instrument },
  runs: rows,
  uncounted,
  judge: {
    changedSinceTheManifest: judgeFiles
      .filter(([file, hash]) => {
        const name = file.slice(file.lastIndexOf("/") + 1);
        return sha256(readFileSync(join(import.meta.dirname, name), "utf8")) !== hash;
      })
      .map(([file]) => file.slice(file.lastIndexOf("/") + 1)),
  },
  manifestSha256,
  manifest,
};
writeFileSync(argument("report"), `${JSON.stringify(report, null, 2)}\n`);
for (const problem of problems) console.error(problem);
console.error(
  `${problems.length} problems; ${recommendation.outcome}; a later proposal is justified: ${recommendation.laterProposalJustified}`
);
process.exit(problems.length === 0 ? 0 : 1);
