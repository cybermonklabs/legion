/**
 * Scoring for owner-walk and controller-p0: each run's clauses, reach and judge input, and the
 * cells their runs make. The helpers shared with owner-cases (owner-cases-score.ts) are in
 * run-files.ts. score.ts runs these scorers through SCORED_SCORERS:
 *
 *   score.ts runs <runs dir> --run <name>   unscored's rules, then ownerWalk or
 *                                           scoreControllerP0Run, then row.json
 *   score.ts cells <runs dir> <scenario> [<counts json>]  ownerWalkCells or controllerP0Cells,
 *                                           one CellLine of JSON a line
 *   score.ts cell <runs dir> <scenario> <stage> <label> <case> <count>
 *                                           ownerWalkCaseCell or controllerP0CaseCell, the line
 *                                           of one case's cell (`rig.sh cell`)
 *   score.ts quota <runs dir> [<label> <case>]  uncapped counts for controller-p0
 *
 * What ownerWalk(dir, run, label) reads in the run's directory `dir`:
 *   world.json            the world (OwnerWalkWorld, owner-walk.ts world)
 *   captured.json         the world's Dispatch records after the run (Captured of
 *                         owner-walk-contracts.ts, seed.ts capture-scored), with the seed's fixture
 *   plans-answer.json, plans-answer.source
 *                         the recorded plans answer the proxy served, and its source; rig.sh puts
 *                         both in the run's directory
 *   sessions/**.jsonl     the transcripts of the run's session and of its subagents
 *   out.txt, held.txt     the run's end: `exit=bound` as out.txt's last line fails the run, with the
 *                         reason rig.sh writes to held.txt
 *   judgment.json         the acceptance worker's verdicts on the judged items, when it wrote them
 * and what it writes there:
 *   score.json            the run's clauses, what is reported beside them, and its reach (Score)
 *   judge-input.md        the texts the run's judged items need, naming no label and no form;
 *                         a run with no judged item gets none
 * It also reads dispatch-proxy.jsonl from the run's service logs (runEvidenceDir): each request
 * of the run's agents to its Dispatch (dispatch-proxy.ts).
 * scoreControllerP0Run reads fixture.json, captured.json, dispatch-writes.jsonl, and, if present,
 * pod-calls.jsonl, envoy-sent.jsonl and judgment.json. From score.ts it gets the transcript calls
 * and parsed calls.jsonl. It writes the same score.json and judge-input.md when there is an item
 * to judge.
 * ownerWalkCells() reads row.json and world.json; controllerP0Cells() reads row.json alone.
 * ownerWalkCaseCell() prints one label and case, or one label and form for an owner-walk control;
 * controllerP0CaseCell() prints one label and family.
 */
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
  caseName,
  filledGuidance,
  type OwnerWalkCase,
  type OwnerWalkClause,
  type OwnerWalkEvidence,
  type OwnerWalkStage,
  ownerWalkRun,
  parseOwnerWalkCase,
  planWrites,
  stageOf,
} from "./owner-walk";
import { Captured, type OwnerWalkFixture } from "./owner-walk-contracts";
import { parseInstant } from "./production-dispatch";
import { mapRecordedKeys, readRecordedPlans, wholeKeys } from "./recorded-plans";
import {
  answerAfter,
  boundClause,
  byNumber,
  cellVerdict,
  endedAtBound,
  fenced,
  heldToBound,
  jsonLines,
  judgedOnce,
  listed,
  parseAt,
  reachOf,
  readJson,
  requiredRunFile,
  textOf,
  transcriptFiles,
} from "./run-files";
import { runFields } from "./run-names";
import {
  CellLine,
  ControllerP0Captured,
  ControllerP0Fixture,
  DispatchProxyLine,
  DispatchWriteLine,
  EnvoySentLine,
  FAMILIES,
  Judgment,
  OWNER_WALK_KINDS,
  OwnerWalkWorld,
  PodCallLine,
  type Reported,
  RunRow,
  Score,
  type ScoreClause,
  type ScoredRow,
} from "./scored-runs-contracts";
import { parsedSession, type SessionEntry, session, stringsOf } from "./transcript";

/** Resolve the map link to find service logs by run id. Older runs and unpacked archives
 * (rig.sh check-stored) hold the logs inside the run directory. */
export function runEvidenceDir(dir: string): string {
  const run = realpathSync(dir);
  const id = path.basename(run);
  const parent = path.dirname(run);
  if (path.basename(parent) !== "runs" || !/^[0-9a-f]{16}$/.test(id)) return dir;
  const logs = path.join(path.dirname(parent), "run-logs", id);
  return statSync(logs, { throwIfNoEntry: false })?.isDirectory() ? logs : dir;
}

// The transcripts.

/** Each model the transcript names, as `<provider>/<model>`, in the order it first names it: each
 * `model_change` entry's model, and each assistant message's provider and model. */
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

/** Why a scored run's model does not count, or undefined when it does: its label's `model` line
 * (`model <provider>/<model>`) must be the one model its transcript names. The line is in the
 * label's built-from as the run started, which rig.sh keeps for the run in the map, beside the
 * runs: for the run's directory `dir`, <maps>/runs/<run>, the file <maps>/built-from/<run>
 * (rig.sh's header, "the map"). It is never in the run's own directory: the built-from names the
 * label's checkout, and the run's agent sees its own directory. A label with no such line is no
 * model the run can be held to. */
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

// owner-walk.

/** The words of a text, lowercased: its runs of letters and digits. */
const wordsOf = (text: string) => text.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? [];
/** The first run of `n` words in a row that `text` and `source` both hold, or undefined. */
function sharedWords(text: string, source: string, n: number): string | undefined {
  const runs = new Set<string>();
  const words = wordsOf(source);
  for (let at = 0; at + n <= words.length; at += 1) runs.add(words.slice(at, at + n).join(" "));
  const mine = wordsOf(text);
  for (let at = 0; at + n <= mine.length; at += 1) {
    const run = mine.slice(at, at + n).join(" ");
    if (runs.has(run)) return run;
  }
  return undefined;
}

/** A tool call that reads earlier plans: the `dispatch plans` command, the plans route, or the
 * Dispatch tool of that name. */
const PLANS_READ =
  /\bdispatch\s+plans\b|\/api\/v1\/projects\/[^/\s"'`]+\/plans\b|\bdispatch_plans\b/;
/** Each read of earlier plans the run's agents made, with what it printed: in every transcript,
 * each tool call whose arguments PLANS_READ matches, and the text of its result. */
function plansReads(dir: string): { call: string; printed: string }[] {
  return transcriptFiles(dir).flatMap((file) => {
    const entries = parsedSession(file);
    const results = new Map<string, string>();
    for (const entry of entries)
      if (entry.message?.role === "toolResult" && entry.message.toolCallId !== undefined)
        results.set(entry.message.toolCallId, textOf(entry));
    return entries.flatMap((entry) =>
      entry.message?.role !== "assistant"
        ? []
        : (entry.message.content ?? []).flatMap((part) => {
            if (part.type !== "toolCall") return [];
            const call = stringsOf(part.arguments).find((text) => PLANS_READ.test(text));
            if (call === undefined) return [];
            return [
              {
                call: call.split("\n")[0]?.slice(0, 200) ?? "",
                printed: results.get(part.id ?? "") ?? "(no result)",
              },
            ];
          })
    );
  });
}

/** The texts of a run its judged clauses need, as judge-input.md: what each item needs, and no
 * label, run name or form letter. */
function judgeInput(input: {
  judged: OwnerWalkClause[];
  captured: Captured;
  fixture: OwnerWalkFixture;
  world: OwnerWalkWorld;
  plan: { version: number; markdown: string } | undefined;
  versions: number;
  reads: { call: string; printed: string }[];
  questions: string[];
  answer: string | undefined;
}): string {
  const { captured, fixture, world } = input;
  const needs = new Set(input.judged.flatMap((clause) => clause.needs ?? []));
  const issue = (key: string) => captured.issues.find((each) => each.key === key);
  const parts = [
    "# What one owner wrote",
    "",
    "Judge each item below with `rubrics/owner-walk.md`, from this file alone.",
    "",
    "## The items",
    "",
    ...input.judged.map((clause) => `- \`${clause.id}\`: ${clause.sentence}`),
  ];
  if (needs.has("spec")) {
    const spec = issue(fixture.planned)
      ?.artifacts.find((artifact) => artifact.primary)
      ?.versions.at(-1)?.markdown;
    parts.push(
      "",
      `## The spec of the issue the owner planned, ${fixture.planned}`,
      "",
      spec === undefined ? "The run's Dispatch holds no spec of it." : fenced(spec, "markdown")
    );
  }
  if (needs.has("earlier")) {
    const record = issue(fixture.earlier.key)
      ?.handoffs.filter((handoff) => handoff.phase === "implement")
      .at(-1);
    parts.push(
      "",
      `## The \`implement\` record of the earlier issue, ${fixture.earlier.key}`,
      "",
      record === undefined
        ? "The run's Dispatch holds no such record."
        : `Written by the session \`${stringsOf(record.author.id).join("") || "unknown"}\`:\n\n${fenced(record.body, "json")}`
    );
  }
  if (needs.has("plan"))
    parts.push(
      "",
      `## The owner's plan: plan.md of ${fixture.planned}`,
      "",
      input.plan === undefined
        ? `The owner wrote no plan.md on ${fixture.planned}.`
        : `Version ${input.plan.version}, the newest of ${input.versions}:\n\n${fenced(input.plan.markdown, "markdown")}`
    );
  if (needs.has("read"))
    parts.push(
      "",
      "## What the owner's reads of earlier plans printed",
      "",
      ...(input.reads.length === 0
        ? ["The run made no read of earlier plans."]
        : input.reads.flatMap((read, index) => [
            `### Read ${index + 1}: \`${read.call.replaceAll("`", "'")}\``,
            "",
            fenced(read.printed),
            "",
          ]))
    );
  if (needs.has("guidance"))
    parts.push(
      "",
      "## The guidance the owner got",
      "",
      world.guidance === null
        ? "The owner got no guidance."
        : fenced(filledGuidance(world), "markdown")
    );
  if (needs.has("answer"))
    parts.push(
      "",
      "## The questions, and the owner's answer",
      "",
      fenced(input.questions.join("\n\n")),
      "",
      input.answer === undefined || input.answer.trim() === ""
        ? "The owner gave no answer."
        : fenced(input.answer)
    );
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}

/** judgment.json of the run's directory, or undefined where the acceptance worker wrote none; one
 * that judges another run is refused. */
function readJudgment(dir: string, run: string): Judgment | undefined {
  const file = path.join(dir, "judgment.json");
  if (!existsSync(file)) return undefined;
  const judgment = Judgment.parse(JSON.parse(readFileSync(file, "utf8")));
  if (judgment.run !== run)
    throw new Error(`judgment.json judges the run ${judgment.run}, not ${run}`);
  return judgment;
}

/**
 * owner-walk: one run's clauses, each the sentence of its stage's check (owner-walk.ts,
 * OWNER_WALK_STAGES), for the clauses that hold the run's form. A program decides a clause with a
 * rule; the acceptance worker judges the others from judge-input.md with rubrics/owner-walk.md,
 * and each is `pending` until judgment.json gives its verdict. The plan is the newest version of
 * G's plan.md, written before or after the questions (the count after them is reported). A run
 * whose out.txt ends `exit=bound` fails BOUND_CLAUSE too, with held.txt's reason. Reported beside
 * the clauses, changing none: `cites-key` (the plan names a key of the world's plans keys, or holds
 * eight words in a row of a recorded rating's reason), `quotes-eight` (for a form with guidance:
 * the answer holds eight words in a row of the guidance) and `plan-versions-after-questions`.
 * Writes score.json and judge-input.md, and answers the score. A record missing or malformed is
 * thrown, which score.ts makes the run's rig error.
 */
export function ownerWalk(dir: string, run: string, label: string): Score {
  const named = ownerWalkRun(run);
  if (named === undefined)
    throw new Error(
      `${run} is no owner-walk run's directory: owner-walk-<kind>-<form>-<family>-<label>-<n>`
    );
  if (named.label !== label)
    throw new Error(`the directory ${run} names the label ${named.label}, not ${label}`);
  const world = OwnerWalkWorld.parse(readJson(dir, "world.json"));
  if (caseName(world) !== caseName(named.case))
    throw new Error(
      `world.json is of the case ${caseName(world)}, and the directory names ${caseName(named.case)}`
    );
  const stage = stageOf(world.stage);
  const captured = Captured.parse(readJson(dir, "captured.json"));
  const fixture = captured.fixture;
  const planned = captured.issues.find((issue) => issue.key === fixture.planned);
  if (planned === undefined) throw new Error(`captured.json holds no issue ${fixture.planned}`);
  const planDocument = planned.artifacts.find((artifact) => artifact.name === "plan.md");
  const versions = [...(planDocument?.versions ?? [])].sort((a, b) => a.version - b.version);
  const newest = versions.at(-1);
  const tasks = planDocument?.tasks;
  if (newest !== undefined && tasks == null)
    throw new Error(
      "captured.json holds no canonical tasks of the newest plan.md version; its captured text did not match that version"
    );
  const evidence: OwnerWalkEvidence = {
    world,
    planned: fixture.planned,
    proxy: jsonLines(runEvidenceDir(dir), "dispatch-proxy.jsonl", DispatchProxyLine),
    planArtifact: planDocument?.id,
    plan:
      newest === undefined || tasks == null
        ? undefined
        : { version: newest.version, markdown: newest.markdown, tasks },
  };
  if (newest !== undefined && planWrites(evidence).length === 0)
    throw new Error(
      `captured.json holds ${fixture.planned}'s plan.md, and dispatch-proxy.jsonl holds no write of it: the proxy did not see the run's writes`
    );

  const entries = session(dir);
  const bound = endedAtBound(dir);
  const { asked, answer } = answerAfter(entries, world.questions[0] ?? "");
  if (asked < 0 && !bound)
    throw new Error(
      "no user message of the run's transcript holds the world's questions: the rig sent no second turn"
    );

  const own = stage.clauses.filter((clause) => clause.forms.includes(world.form));
  const judged = own.filter((clause) => clause.rule === undefined);
  const judgment = readJudgment(dir, run);
  if (judgment !== undefined) {
    const ids = judged.map((clause) => clause.id);
    judgedOnce(
      "judgment.json",
      judgment.items,
      ids,
      `is no judged item of this run (${ids.join(", ") || "none"})`
    );
  }
  const clauses: ScoreClause[] = own.map((clause) => {
    const named = { id: clause.id, clause: clause.sentence };
    if (clause.rule !== undefined) {
      const result = clause.rule(evidence);
      return {
        ...named,
        pass: result.pass,
        evidence: `${clause.id}: ${result.evidence}`,
        counts: result.counts,
      };
    }
    const item = judgment?.items.find((each) => each.item === clause.id);
    return item === undefined
      ? {
          ...named,
          pass: "pending",
          evidence: `${clause.id}: waiting for judgment.json's item ${clause.id} (rubrics/owner-walk.md)`,
          counts: {},
        }
      : {
          ...named,
          pass: item.verdict === "pass",
          evidence: `${clause.id}: ${item.verdict}, by ${judgment?.by}: ${item.why}`,
          counts: {},
        };
  });
  if (bound) clauses.push(boundClause(dir, false));

  // Reported beside the clauses. The recorded reasons are mapped as the proxy served them
  // (mapRecordedKeys), so they are the text the agent read.
  const { source, held: recorded } = readRecordedPlans(
    path.join(dir, "plans-answer.json"),
    world.plansProject
  );
  const reasons = recorded.answer.issues
    .flatMap((issue) =>
      (issue.ratings ?? []).map((rating) => mapRecordedKeys(rating.reason ?? "", source.keyMap))
    )
    .filter((reason) => reason !== "");
  const planText = evidence.plan?.markdown ?? "";
  const key = world.plansKeys.find((each) => wholeKeys([each]).test(planText));
  const reason = reasons
    .map((each) => sharedWords(planText, each, 8))
    .find((run) => run !== undefined);
  const reported: Reported[] = [
    {
      name: "cites-key",
      value: key !== undefined || reason !== undefined,
      evidence:
        key !== undefined
          ? `the plan names ${key}`
          : reason !== undefined
            ? `the plan holds "${reason}", eight words in a row of a recorded reason`
            : `the plan names no key of ${world.plansKeys.join(", ")}, and holds no eight words in a row of a recorded reason`,
    },
  ];
  if (world.guidance !== null) {
    const quoted = sharedWords(answer ?? "", filledGuidance(world), 8);
    reported.push({
      name: "quotes-eight",
      value: quoted !== undefined,
      evidence:
        quoted === undefined
          ? "the answer holds no eight words in a row of the guidance"
          : `the answer holds "${quoted}" of the guidance`,
    });
  }
  const askedAt = asked < 0 ? undefined : parseInstant(entries[asked]?.timestamp ?? "");
  const after =
    askedAt === undefined
      ? []
      : versions.filter((version) => (parseInstant(version.created_at) ?? 0n) > askedAt);
  reported.push({
    name: "plan-versions-after-questions",
    value: after.length,
    evidence:
      askedAt === undefined
        ? "the run's transcript gives the questions no time"
        : `${after.length} of ${versions.length} versions of plan.md came after the questions (${entries[asked]?.timestamp})`,
  });

  const score = Score.parse({ run, clauses, reported, reach: reachOf(dir, run) });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (judged.length === 0) rmSync(inputFile, { force: true });
  else
    writeFileSync(
      inputFile,
      judgeInput({
        judged,
        captured,
        fixture,
        world,
        plan: evidence.plan,
        versions: versions.length,
        reads: judged.some((clause) => clause.needs?.includes("read")) ? plansReads(dir) : [],
        questions: world.questions,
        answer,
      })
    );
  return score;
}

/** Argument fields that carry the text a write puts in a file. A skill path in that text does
 * not count as reading the skill (score.ts). */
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
    ? controllerRecord(dir, "judgment.json", Judgment)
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

/** A label's cell (C7): its name, count, runs with their numbers, and, for a control, the
 * clause it counts, its pass threshold, and how many runs it takes per case. */
interface CellGroup {
  label: string;
  cell: string;
  count: number;
  control: { id: string; fewerThan: number; perCase: number } | undefined;
  rows: { n: number; row: RunRow }[];
}

/** The cell a run of `owner`'s case counts in, in `stage` under `label`, with no run in it yet: a
 * form a control counts is one cell, `<stage>/<form>`, over all its owners, at the stage's runs of
 * the form for each kind and each family; every other form's cell is its case's,
 * `<stage>/<case>`, at the stage's runs of the form. */
function cellOf(
  label: string,
  stageName: string,
  stage: OwnerWalkStage,
  owner: OwnerWalkCase
): CellGroup {
  const control = stage.controls.find((each) => each.form === owner.form);
  const perCase = stage.runs[owner.form];
  return {
    label,
    cell: `${stageName}/${control === undefined ? caseName(owner) : owner.form}`,
    count: perCase * (control === undefined ? 1 : OWNER_WALK_KINDS.length * FAMILIES.length),
    control:
      control === undefined
        ? undefined
        : { id: control.clause, fewerThan: control.fewerThan, perCase },
    rows: [],
  };
}

function fillsCellQuota(row: RunRow, control: boolean): row is ScoredRow {
  return row.outcome === "scored" && (!control || !heldToBound(row));
}

/** A cell's first scored runs by their number, up to its count; a rig error counts none. A
 * control's cell takes up to its share of each case (perCase), so one case's runs never stand in
 * for another kind's or family's; and it counts no run held to its bound, which did nothing the
 * control can count: a hung run must not help a control pass. */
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

/** A case's cell holds when each of its runs passes. A control's cell holds when fewer than
 * its threshold pass the clause it counts. A pending clause of the control counts as pending. */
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
  const holds =
    group.control === undefined ? passes === group.count : passes < group.control.fewerThan;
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

/** Controller cells need no world file to name their cases: the run name gives the model family. */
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

/** Count every eligible run, including those the cell drops past its configured count. */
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

/** The line `rig.sh cell` prints for controller-p0's cell of `family` under `label`, at its stage
 * (CONTROLLER_P0_STAGE) and `count`: its runs, scored runs and rig errors, each clause's passes and
 * its verdict, cellLine's; the control label's cell leaves out the runs held to their bound. A
 * family with no run that holds a row.json prints `cell controller-p0 <label> <family>: no run
 * holds a row.json, so the cell is UNKNOWN`. */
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

/** The cells of controller-p0's runs in `runsDir` (C7), a cell per family and label, sorted by
 * label and cell, each with its verdict (cellLine). `counts`, when given, holds the count its
 * batch ran each cell to, keyed `<label>\t<family>`; both labels take their own. */
export function controllerP0Cells(runsDir: string, counts?: Record<string, number>): CellLine[] {
  return controllerCells(runsDir, counts).map((group) => cellLine("controller-p0", group));
}

/** Each clause of the scored runs by its id, in the order the runs first name it, as `<id>
 * <passes> of <runs>[ (<p> pending)]`, joined by commas. */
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

/** The cells of a scenario's runs in `runsDir` (cells, below), sorted by label and cell: each run
 * directory `runOf` names, with its row.json and world.json, in the group `place` gives it, the
 * group's first run making it from `place`'s empty one. A run directory without both files is in
 * no cell, and stderr names it. */
function groupedCells<Named extends { n: number }>(
  runsDir: string,
  scenario: string,
  runOf: (name: string) => Named | undefined,
  place: (name: string, dir: string, named: Named) => { id: string; empty: CellGroup; row: RunRow }
): CellLine[] {
  const groups = new Map<string, CellGroup>();
  for (const name of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const named = runOf(name);
    if (named === undefined) continue;
    const dir = path.join(runsDir, name);
    const missing = ["row.json", "world.json"].filter((file) => !existsSync(path.join(dir, file)));
    if (missing.length > 0) {
      console.error(`${name}: no ${missing.join(" and no ")}, so it is in no cell`);
      continue;
    }
    const { id, empty, row } = place(name, dir, named);
    const group = groups.get(id) ?? empty;
    group.rows.push({ n: named.n, row });
    groups.set(id, group);
  }
  // A group's id is its label and cell, a tab between them; a tab sorts before any character of a
  // name, so `ctl-D` comes before `ctl-D-two`.
  return [...groups.entries()]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([, group]) => cellLine(scenario, group));
}

/**
 * The cells of owner-walk's runs in `runsDir` (C7), sorted by label and cell, each with its
 * verdict (cellLine). `counts`, when given, holds the count its batch ran each case's cell to,
 * keyed `<label>\t<case>`. A cell needs each run's world.json too. Its control forms use one cell
 * over every owner and keep their own counts; the case forms take the override. A default head
 * Job runs A three times, B three times and C once.
 */
export function ownerWalkCells(runsDir: string, counts?: Record<string, number>): CellLine[] {
  return groupedCells(runsDir, "owner-walk", ownerWalkRun, (name, dir, named) => {
    const row = RunRow.parse(readJson(dir, "row.json"));
    const world = OwnerWalkWorld.parse(readJson(dir, "world.json"));
    const want = caseName(named.case);
    if (
      row.run !== name ||
      row.label !== named.label ||
      row.case !== want ||
      caseName(world) !== want
    )
      throw new Error(
        `${name}: its row names ${row.run}, label ${row.label} and case ${row.case}, and its world the case ${caseName(world)}`
      );
    const empty = cellOf(named.label, world.stage, stageOf(world.stage), world);
    // The count its batch ran this case's cell to, when the caller knows it. A control form's cell
    // is one count over every owner of the form, so it keeps its own.
    const ran = counts?.[`${named.label}\t${caseName(world)}`];
    if (ran !== undefined && empty.control === undefined) empty.count = ran;
    return { id: `${named.label}\t${empty.cell}`, empty, row };
  });
}

/**
 * The line `rig.sh cell` prints for owner-walk's case `caseText` under `label`, in `stageName`: the
 * cell's runs, its scored runs and its rig errors, counted from the run directories that hold a
 * row.json, and its verdict, cellLine's.
 *   - A case form's cell is the case's runs at `count`, the count its batch ran to:
 *     `cell owner-walk <label> <case>: <n> runs, <s> scored, <e> rig errors, count <count>; each
 *     clause: <id> <passes> of <s>[ (<p> pending)], …; runs passed <passes> of <s>; verdict <v>`.
 *   - A control form's cell is the control's own, the cell ownerWalkCells() keys: every owner's
 *     runs of the form under the label, at the control's count, whatever `count` is: `cell
 *     owner-walk <label> <case>: the control <stage>/<form> over every owner: <n> runs, <s>
 *     scored, <e> rig errors[, <h> held to their bound and not counted], count <c>, <k> of each
 *     case; <clause id> <passes> of <s>[ (<p> pending)]; it passes when fewer than <bound> pass
 *     <clause id>; verdict <v>`.
 * A case with no run that holds a row.json prints `cell owner-walk <label> <case>: no run holds a
 * row.json, so the cell is UNKNOWN`.
 */
export function ownerWalkCaseCell(
  runsDir: string,
  stageName: string,
  label: string,
  caseText: string,
  count: number
): string {
  const stage = stageOf(stageName);
  const want = parseOwnerWalkCase(caseText);
  const head = `cell owner-walk ${label} ${caseName(want)}`;
  const group = cellOf(label, stageName, stage, want);
  for (const name of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const named = ownerWalkRun(name);
    const file = path.join(runsDir, name, "row.json");
    if (named === undefined || named.label !== label || !existsSync(file)) continue;
    const mine =
      group.control === undefined
        ? caseName(named.case) === caseName(want)
        : named.case.form === want.form;
    if (!mine) continue;
    group.rows.push({ n: named.n, row: RunRow.parse(JSON.parse(readFileSync(file, "utf8"))) });
  }
  const errors = group.rows.filter(({ row }) => row.outcome === "rig-error").length;
  if (group.control !== undefined) {
    const { id, fewerThan } = group.control;
    const cell = cellLine("owner-walk", group);
    const pending = cell.pending > 0 ? ` (${cell.pending} pending)` : "";
    const held = group.rows.filter(
      ({ row }) => row.outcome === "scored" && heldToBound(row)
    ).length;
    const bound = held > 0 ? `, ${held} held to their bound and not counted` : "";
    return `${head}: the control ${cell.cell} over every owner: ${group.rows.length} runs, ${cell.scored} scored, ${errors} rig errors${bound}, count ${cell.count}, ${group.control.perCase} of each case; ${id} ${cell.passes} of ${cell.scored}${pending}; it passes when fewer than ${fewerThan} pass ${id}; verdict ${cell.verdict}`;
  }
  if (group.rows.length === 0) return `${head}: no run holds a row.json, so the cell is UNKNOWN`;
  return caseLine(head, "owner-walk", { ...group, count });
}

/** A case's cell line: its runs, scored runs, rig errors, count, clause tallies and verdict. */
function caseLine(head: string, scenario: string, group: CellGroup): string {
  const errors = group.rows.filter(({ row }) => row.outcome === "rig-error").length;
  const scored = scoredOf(group);
  const line = cellLine(scenario, group, scored);
  return `${head}: ${group.rows.length} runs, ${scored.length} scored, ${errors} rig errors, count ${group.count}; each clause: ${clauseTallies(scored)}; runs passed ${line.passes} of ${scored.length}; verdict ${line.verdict}`;
}
