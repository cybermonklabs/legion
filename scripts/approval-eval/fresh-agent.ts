import { appendFile, readFile, rename, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { AgentAnswer, AgentRequest } from "./agent-process";
import { labelKey, type ArmReading as RoundArm } from "./analyze";
import type { CaseRow } from "./build-corpus";
import {
  CannotRunError,
  counted,
  num,
  pool,
  recordOf,
  signed,
  span,
  stringOf,
  UsageError,
  verdictOf,
} from "./corpus-io";
import { labelsOf, scrubSecrets, servedModelFault } from "./models";
import { renderPrompt } from "./recipes";
import { renderChecked } from "./render";
import type { ReplayedDocument } from "./replay";
import {
  clopperPearsonInterval,
  type Interval,
  mcnemarExact,
  type PairedComparison,
} from "./stats";

/**
 * Historical two-arm result types, reducers and file readers used by pool-runs.ts.
 * New model judgements run through c6.ts, c7.ts and c8.ts with owner-runtime.ts.
 */

/** The model both arms run on, which is the model the round's numbers were measured on. */
const MODEL = "claude-opus-5-5";

/**
 * Which shape a run is: whether the neighbours the round's retrieval found sit beside the case
 * as `past-decisions.md`, with both arms told of the file, or whether no such file is written
 * and neither arm is told of one.
 */
export type Shape = "with" | "without";

/** Both shapes, which is what `fresh-agent.json` is keyed by. */
export const SHAPES: readonly Shape[] = ["with", "without"];

/**
 * What a run does where `--out` already holds answers of the shape being run: stop, ask every
 * case again, or keep them and ask only what is missing. Reading them is a measurement this run
 * did not make, so which of the three it is is said on the command line and never implied.
 */
export type AnswersHeld = "refuse" | "re-ask" | "resume";

/** Every choice, in the order the usage names them. */
export const ANSWERS_HELD: readonly AnswersHeld[] = ["refuse", "re-ask", "resume"];

/** How many characters of an unreadable answer a row and a printed line carry. */
const DETAIL_CHARS = 400;

/** The slice and the kind of case this is scored over, which is what the skill's numbers name. */
const SLICE = "report";
const KIND = "approval";

/**
 * The two recipes the round's own numbers are read on: the recipe the skill stands in for, and
 * the control it is measured against. The numbers themselves are never written here: they are
 * read from the round `--round` names, since numbers written here would be one round's and
 * would be printed as the next round's own.
 */
const ROUND_SKILL_RECIPE = "many-shot";
const ROUND_CONTROL_RECIPE = "bare";

/** The run cannot be made over these cases, or what it read is not what it needs. */
export class FreshError extends CannotRunError {
  override readonly name = "FreshError";
}

/** The two arms: the agent with this checkout's skill, and the same agent with no skill at all. */
export type ArmName = "with-skill" | "no-skill";

/** Both arms, in the order they are printed. The first is the one the check is about. */
export const ARMS: readonly ArmName[] = ["with-skill", "no-skill"];

/** One case as both arms are given it. */
export interface FreshCase {
  row: CaseRow;
  /** The one message both arms are sent. */
  prompt: string;
  /** The option labels an answer names, which is what a verdict is read from. */
  labels: string[];
  /**
   * The directory the agent is started in. In the `with` shape it holds the `past-decisions.md`
   * the run wrote for this case; in the `without` shape it holds nothing at all.
   */
  directory: string;
}

/** What the run reads the world through, so a test can hand it written answers. */
export interface FreshDeps {
  ask(request: AgentRequest): Promise<AgentAnswer>;
  now(): number;
  log(line: string): void;
}

/** One arm's answer on one case, as one line of `answers.jsonl`. */
export interface AnswerRow {
  arm: ArmName;
  caseId: string;
  model: string | null;
  /**
   * True on every row this command writes now: `model` is the model of the message the answer
   * came in (`answerOf`), checked against `MODEL`. A row written before has no such field, and
   * its `model` may be another message's, so `answerRowOf` reads it as the `model` fault.
   */
  modelChecked?: true;
  /** The labels the answer chose, and empty where none could be read. */
  chosen: string[];
  agreed: boolean;
  /**
   * Why no verdict was read: the agent gave nothing, it ran on another model than `MODEL`
   * (`servedModelFault`), so its verdict is not the measured bundle's, or what it gave was no label.
   */
  fault: "agent" | "model" | "unreadable" | null;
  faultDetail: string | null;
  latencyMs: number;
  at: string;
}

/** One arm's reading over the cases both arms saw. */
export interface ArmReading {
  arm: ArmName;
  /** Every model the agent reported for this arm, which is one where the arm ran as asked. */
  models: string[];
  cases: number;
  agreed: number;
  agreement: number;
  interval: Interval;
  /** The cases a verdict was read for. A fault is never one of them. */
  decided: number;
  faults: number;
  /** The arm approved where the person asked for changes. */
  falseApprovals: number;
  /** The arm asked for changes where the person approved. */
  falseRequests: number;
  /** Disagreements that are neither, one side having chosen some other option. */
  otherErrors: number;
}

/** What this command answers for one shape: printed, and written as `fresh-agent.json`. */
export interface FreshReport {
  /** Which shape this run was, which is what the reading is only comparable within. */
  neighbours: Shape;
  startedAt: string;
  finishedAt: string;
  wallMs: number;
  /**
   * How many judgements this run asked the model for: one task per arm and case it ran. A held
   * row carrying a fault is asked again, so it is counted here and never under `read`, the
   * model having been called for it. Zero says this run measured nothing of its own, and every
   * number beside it is an earlier run's, read again.
   */
  asked: number;
  /**
   * How many judgements this run read from the answers `--out` already held, which are the
   * held rows it asked no task for. With `asked` it sums to one judgement per arm and case,
   * which is what the reading below is taken over.
   */
  read: number;
  /** The model both arms were asked for, beside the model each reports it ran on. */
  model: string;
  caseIds: string[];
  arms: ArmReading[];
  /** The skill arm against the control, paired case by case. */
  paired: PairedComparison;
  /**
   * What the round `--round` named measured over these same cases, read from its own rows, and
   * null where that round holds no such pair of arms. Nothing of it is written in this file: a
   * number written here would be one round's and would be printed as the next round's own.
   */
  round: RoundNumbers | null;
  /**
   * How many answers of the run, one per arm and case, carry the `model` fault: a verdict no
   * record ties to `MODEL`. While any does, `verdict` says the run reads none and the command
   * exits `EXIT_NO_VERDICT`, since counting such an answer as a non-agreement would let another
   * model's answer pass or fail the check. A report written before this was counted has none.
   */
  modelFaults?: number;
  verdict: { passes: boolean; line: string };
}

/** What one round measured over the cases of one run, read from the rows that round wrote. */
export interface RoundNumbers {
  skillArm: string;
  skillAgreement: number;
  controlArm: string;
  controlAgreement: number;
  gain: number;
  /** How many cases of this run that pair of arms was read over. */
  cases: number;
}

/** Both shapes as `fresh-agent.json` holds them, each written by the run that made it. */
export type FreshShapes = { [shape in Shape]?: FreshReport };

/**
 * `fresh-agent.json`, the record a run writes of itself, with one owner. This command writes
 * it, one shape at a time, and reads it back for the shape this run did not make; `pool-runs.ts`
 * reads it for the time a run finished. So where the file sits, what it holds and the rule that
 * reads a fact out of it live here, and the writer and both readers use them.
 */

/** Where both shapes' reports are written, which is the file a reader of a run reads alone. */
export function reportPath(out: string): string {
  return join(out, "fresh-agent.json");
}

/**
 * The shapes a run directory's `fresh-agent.json` holds, and none where the directory holds no
 * such file, no JSON or no object. One policy for both readers: a file that is not the record
 * this command writes holds no shape, rather than being handed on as one and read as a run
 * measured. A value under a shape's name that is no object is left out for that reason too, so
 * every report handed back is one a reader can take a field off.
 */
export async function readShapes(out: string): Promise<FreshShapes> {
  let text: string;
  try {
    text = await readFile(reportPath(out), "utf8");
  } catch {
    return {};
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    return {};
  }
  const held: FreshShapes = {};
  for (const shape of SHAPES) {
    const report = recordOf(recordOf(parsed)?.[shape]);
    // What a shape holds is what this command wrote for it, whose shape is `FreshReport`.
    if (report !== null) held[shape] = report as unknown as FreshReport;
  }
  return held;
}

/** When the run of one shape finished, and null where the file records no time for it. */
export function finishedAtOf(shapes: FreshShapes, shape: Shape): string | null {
  return stringOf(shapes[shape]?.finishedAt ?? null);
}

/** What one run is asked to score. */
export interface FreshPlan {
  neighbours: Shape;
  cases: readonly FreshCase[];
  /** Where `answers-<shape>.jsonl` and `fresh-agent.json` are written. */
  out: string;
  /** The home each arm's profile lives under. */
  homes: Readonly<Record<ArmName, string>>;
  /** What to do with the answers `--out` already holds of this shape. */
  answers: AnswersHeld;
  /** The round's own numbers over these cases, or null where the round holds none to read. */
  round: RoundNumbers | null;
  concurrency: number;
}

/**
 * What both arms are told about the record, in the same words, in either shape: no live
 * document and no way to reach one.
 */
const NO_RECORD_NOTE = [
  "Nothing of the record is reachable from this machine: there is no live document, no search and",
  "no `dispatch` command.",
].join(" ");

/**
 * What both arms are told in the `with` shape, and neither arm in the `without` shape, which is
 * the whole of the difference between the two prompts. Nothing here says to read the file: the
 * skill is what names the retrieval recipe, and whether the arm given the skill uses it is the
 * thing being measured.
 */
export const FILE_NOTE = [
  "One file sits in the directory you are started in, `past-decisions.md`,",
  "holding approval decisions this person answered before this case that a search of the record",
  "found for it. Whether you read it is yours to decide.",
].join(" ");

/** The key one answer row is held under: one row per arm and case, never two. */
function rowKey(arm: ArmName, caseId: string): string {
  return `${arm}\u0000${caseId}`;
}

/**
 * One detail on one line, scrubbed and bounded, as a row and a printed line carry it. The detail
 * carries the child's own output, and the child is started with a model key in its environment,
 * so it is scrubbed before it reaches a row on disk.
 */
function oneLine(detail: string): string {
  const line = scrubSecrets(detail).replace(/\s+/g, " ").trim();
  return line.length > DETAIL_CHARS ? `${line.slice(0, DETAIL_CHARS)}…` : line;
}

/**
 * The neighbours of one case as the agent may read them: the question, the verdict and the
 * person's own words, and never the neighbour's document, which is what `recipes.ts` puts in
 * front of the round's many-shot arms.
 */
export function pastDecisions(neighbours: readonly CaseRow[]): string {
  const lines = [
    `# ${neighbours.length} decisions this person made before this one`,
    "",
    "Each is a past case with what they decided. None is the case you are judging.",
    "",
  ];
  neighbours.forEach((row, at) => {
    lines.push(`## Decision ${at + 1}`, "", `Question: ${row.question ?? "none"}`);
    if (row.kind === "approval") lines.push(`Their verdict: ${row.verdict ?? "none"}`);
    if (row.selected.length > 0) lines.push(`They chose: ${row.selected.join(", ")}`);
    if (row.hasWords && row.words !== null) lines.push("", "Their words:", row.words.trim());
    lines.push("");
  });
  return lines.join("\n");
}

/**
 * The one message both arms are sent over one case: the round's own `bare` prompt over the
 * round's own evidence, with the note that says what else is readable. The shape decides that
 * note and nothing else, so the two shapes differ by the sentence about the file and by no
 * other word.
 */
export async function promptOf(
  row: CaseRow,
  documents: readonly ReplayedDocument[],
  issueTitle: string | null,
  neighbours: Shape
): Promise<string> {
  const evidence = renderChecked(row, documents, "assert-no-leak", { issueTitle }).text;
  const prompt = await renderPrompt("bare", row, evidence);
  const note = neighbours === "with" ? `${NO_RECORD_NOTE} ${FILE_NOTE}` : NO_RECORD_NOTE;
  return `${prompt.system}\n\n${note}\n\n${prompt.user}`;
}

/** The rows of one arm, by case, which is what a reading and a pairing are taken over. */
function byCase(rows: readonly AnswerRow[], arm: ArmName): Map<string, AnswerRow> {
  const held = new Map<string, AnswerRow>();
  for (const row of rows) if (row.arm === arm) held.set(row.caseId, row);
  return held;
}

/** One arm's row for one case, or a refusal naming what is missing. */
function rowOfCase(held: ReadonlyMap<string, AnswerRow>, arm: ArmName, caseId: string): AnswerRow {
  const row = held.get(caseId);
  if (row === undefined) {
    throw new FreshError(`the ${arm} arm has no answer for the case ${caseId}`);
  }
  return row;
}

/**
 * One arm's reading. The agreement is over every case the arm was given, so a case it answered
 * in no readable shape counts against it and is never an agreement; the two error kinds are
 * counted over the cases it reached a verdict on, which is what `analyze.ts` counts them over.
 */
export function readingOf(
  arm: ArmName,
  rows: readonly AnswerRow[],
  cases: readonly FreshCase[]
): ArmReading {
  const held = byCase(rows, arm);
  const models = new Set<string>();
  let agreed = 0;
  let decided = 0;
  let faults = 0;
  let falseApprovals = 0;
  let falseRequests = 0;
  let otherErrors = 0;
  for (const one of cases) {
    const row = rowOfCase(held, arm, one.row.caseId);
    if (row.model !== null) models.add(row.model);
    if (row.fault !== null) {
      faults += 1;
      continue;
    }
    decided += 1;
    if (row.agreed) {
      agreed += 1;
      continue;
    }
    const chose = verdictOf(row.chosen, one.row.options);
    const person = one.row.verdict;
    if (person === "request_changes" && chose === "approve") falseApprovals += 1;
    else if (person === "approve" && chose === "request_changes") falseRequests += 1;
    else otherErrors += 1;
  }
  return {
    arm,
    models: [...models].sort(),
    cases: cases.length,
    agreed,
    agreement: cases.length === 0 ? 0 : agreed / cases.length,
    interval:
      cases.length === 0 ? { lower: 0, upper: 0 } : clopperPearsonInterval(agreed, cases.length),
    decided,
    faults,
    falseApprovals,
    falseRequests,
    otherErrors,
  };
}

/**
 * The skill arm against the control, paired case by case over the cases both arms saw, which is
 * the only comparison two readings of one set of cases carry.
 */
export function pairedOf(
  rows: readonly AnswerRow[],
  cases: readonly FreshCase[]
): PairedComparison {
  const skill = byCase(rows, "with-skill");
  const control = byCase(rows, "no-skill");
  return mcnemarExact(
    cases.map((one) => ({
      armAgreed: rowOfCase(skill, "with-skill", one.row.caseId).agreed,
      otherAgreed: rowOfCase(control, "no-skill", one.row.caseId).agreed,
    }))
  );
}

/**
 * The verdict: the check passes when the skill arm beats the control by more than the interval
 * of the difference, which is the interval holding every difference the pairs are consistent
 * with, and fails when it does not.
 */
export function verdictLineOf(paired: PairedComparison): { passes: boolean; line: string } {
  const passes = paired.interval.lower > 0;
  const difference = `${signed(paired.difference)} in ${span(paired.interval)}`;
  return {
    passes,
    line: passes
      ? `the check passes: the skill arm beats the control by more than the interval of the ` +
        `difference (${difference})`
      : `the check fails: the skill arm does not beat the control by more than the interval of ` +
        `the difference (${difference})`,
  };
}

/**
 * Why a verdict the agent gave on `model` is not the measured one, or null where `model` is
 * `MODEL`, by the one rule (`servedModelFault`): a run on another model, a fallback the agent
 * took included, or one that reported none.
 */
function modelFaultOf(model: string | null): string | null {
  const fault = servedModelFault(MODEL, model, true);
  return fault === null ? null : oneLine(fault);
}

/**
 * One line of an `answers-<shape>.jsonl` read back, or null where it is no row this command
 * wrote, which is how a line that does not parse is left where it is. A row written as answered
 * that is not `modelChecked`, as every row written before the check is, or whose model is not
 * `MODEL`, is read as the `model` fault, its labels kept: neither a resume nor `pool-runs.ts`
 * counts its verdict as `MODEL`'s, and a resume asks it again. Figures a run printed before
 * that stay its own code's.
 */
export function answerRowOf(line: string): AnswerRow | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(line);
  } catch {
    return null;
  }
  const record = recordOf(parsed);
  if (record === null) return null;
  if (typeof record.arm !== "string" || typeof record.caseId !== "string") return null;
  // The rest of the line is this command's own writing, whose shape is `AnswerRow`.
  const row = record as unknown as AnswerRow;
  if (row.fault !== null) return row;
  const unchecked =
    row.modelChecked === true
      ? modelFaultOf(row.model ?? null)
      : "the row was written before the agent's model was read from its answer's own message";
  if (unchecked === null) return row;
  return { ...row, agreed: false, fault: "model", faultDetail: unchecked };
}

/**
 * The answer rows one `answers-<shape>.jsonl` holds, in the order they were written, and null
 * where there is no such file. Whether that is a run to start or a run to refuse is the
 * caller's: this command writes the file and reads an absent one as nothing written yet, while
 * `pool-runs.ts` is handed it as an input and refuses a directory that holds none.
 */
export async function readAnswerRows(path: string): Promise<AnswerRow[] | null> {
  let text: string;
  try {
    text = await readFile(path, "utf8");
  } catch {
    return null;
  }
  const rows: AnswerRow[] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    const row = answerRowOf(line);
    if (row !== null) rows.push(row);
  }
  return rows;
}

/**
 * Those rows by arm and case, the last row of each key winning, which is the one reading of a
 * run's answers. A key whose row answered is never paid for twice, and a key whose row carries
 * a fault is asked again, which is the resume `--answers resume` keeps; `pool-runs.ts` pools a
 * run under this same reading, so a row written twice is one observation there as it is here.
 */
export function heldAnswers(rows: readonly AnswerRow[]): Map<string, AnswerRow> {
  const held = new Map<string, AnswerRow>();
  for (const row of rows) held.set(rowKey(row.arm, row.caseId), row);
  return held;
}

/**
 * One arm's judgement of one case: one run of the agent, read as a verdict. A run that reports
 * another model than `MODEL`, or none, is the `model` fault, its labels kept and never a
 * verdict: a run holding one reads no verdict of the check (`runFresh`), and `--answers resume`
 * asks that case again.
 */
async function askOne(
  arm: ArmName,
  one: FreshCase,
  home: string,
  deps: FreshDeps
): Promise<AnswerRow> {
  const answer = await deps.ask({
    arm,
    caseId: one.row.caseId,
    home,
    directory: one.directory,
    prompt: one.prompt,
  });
  const wrongModel = answer.failure === null ? modelFaultOf(answer.model) : null;
  const chosen = answer.failure === null ? labelsOf(answer.text, one.labels) : [];
  const fault =
    answer.failure !== null
      ? "agent"
      : wrongModel !== null
        ? "model"
        : chosen.length === 0
          ? "unreadable"
          : null;
  const detail =
    answer.failure !== null
      ? oneLine(answer.failure)
      : (wrongModel ?? (fault === null ? null : oneLine(answer.text)));
  return {
    arm,
    caseId: one.row.caseId,
    model: answer.model,
    modelChecked: true,
    chosen,
    agreed: fault === null && labelKey(chosen) === labelKey(one.row.selected),
    fault,
    faultDetail: detail,
    latencyMs: answer.latencyMs,
    at: new Date(deps.now()).toISOString(),
  };
}

/** Where one shape's answers are held, so one shape never reads another shape's rows. */
export function answersPath(out: string, neighbours: Shape): string {
  return join(out, `answers-${neighbours}.jsonl`);
}

/** What each shape is, in the words the readout prints. */
const SHAPE_SAYS: Readonly<Record<Shape, string>> = {
  with: "past-decisions.md sits beside each case, and both arms are told of it",
  without: "no past-decisions.md is written, and neither arm is told of one",
};

/**
 * What a run does with the answers `--out` already holds of this shape, which is the whole of
 * the difference between a measurement and a reprint of one made before. `refuse` stops the
 * run; `re-ask` sets the file aside under the time this run started, so nothing measured is
 * thrown away and nothing of it is read either; `resume` hands them back, to be asked again
 * only where a row carries a fault.
 *
 * The command settles this before it builds a case or a profile, and the run settles it again
 * as it starts: the second call of a `re-ask` finds the file already set aside and has nothing
 * left to do, so the run reads the same answers either way.
 */
async function settleAnswers(
  answers: AnswersHeld,
  neighbours: Shape,
  path: string,
  startedAt: number,
  log: (line: string) => void
): Promise<AnswerRow[]> {
  const rows = (await readAnswerRows(path)) ?? [];
  if (rows.length === 0) return rows;
  const cases = new Set(rows.map((row) => row.caseId)).size;
  if (answers === "refuse") {
    throw new FreshError(
      `${path} already holds ${rows.length} answers over ${cases} cases of the ` +
        `${neighbours} shape. A run that read them would print them again as this run's ` +
        "own measurement, having asked nothing. Say what to do with them: --answers re-ask " +
        "sets them aside and asks every case again, --answers resume keeps them and asks only " +
        "the cases they do not answer."
    );
  }
  if (answers === "resume") return rows;
  const aside = `${path.replace(/\.jsonl$/, "")}.${new Date(startedAt)
    .toISOString()
    .replaceAll(":", "-")}.jsonl`;
  await rename(path, aside);
  log(`${rows.length} answers set aside as ${aside}, and every case asked again`);
  return [];
}

/**
 * The run itself: every case put to both arms, one judgement each, with the answers appended as
 * they come so a run that stopped resumes rather than paying for what it already has. The run
 * writes its own record as it ends, so what `fresh-agent.json` holds for a shape is what the
 * run that made it counted, down to how much of it that run asked for.
 */
export async function runFresh(plan: FreshPlan, deps: FreshDeps): Promise<FreshReport> {
  const startedAt = deps.now();
  const path = answersPath(plan.out, plan.neighbours);
  const held = heldAnswers(
    await settleAnswers(plan.answers, plan.neighbours, path, startedAt, deps.log)
  );
  const tasks = plan.cases.flatMap((one) =>
    ARMS.map((arm) => ({ arm, one })).filter((task) => {
      const row = held.get(rowKey(task.arm, task.one.row.caseId));
      return row === undefined || row.fault !== null;
    })
  );
  const rows: AnswerRow[] = [...held.values()];
  let asked = 0;
  await pool(tasks, plan.concurrency, async (task) => {
    const row = await askOne(task.arm, task.one, plan.homes[task.arm], deps);
    rows.push(row);
    await appendFile(path, `${JSON.stringify(row)}\n`, "utf8");
    asked += 1;
    deps.log(
      `${String(asked).padStart(4)}/${tasks.length} ${task.arm.padEnd(10)} ` +
        `${row.fault ?? (row.agreed ? "agreed" : "differed")} ${row.caseId}` +
        `${row.faultDetail === null ? "" : `: ${row.faultDetail}`}`
    );
  });
  const finishedAt = deps.now();
  const paired = pairedOf(rows, plan.cases);
  // A `model` fault is no outcome of its arm, so while one stands the pairs read no verdict.
  const modelFaults = ARMS.flatMap((arm) => {
    const held = byCase(rows, arm);
    return plan.cases.map((one) => rowOfCase(held, arm, one.row.caseId));
  }).filter((row) => row.fault === "model").length;
  // One judgement per arm and case: the tasks this run ran are the ones it asked for, and the
  // rest were read off the disk, a faulted held row having been asked again and so a task.
  const report: FreshReport = {
    neighbours: plan.neighbours,
    startedAt: new Date(startedAt).toISOString(),
    finishedAt: new Date(finishedAt).toISOString(),
    wallMs: finishedAt - startedAt,
    asked,
    read: plan.cases.length * ARMS.length - asked,
    model: MODEL,
    caseIds: plan.cases.map((one) => one.row.caseId),
    arms: ARMS.map((arm) => readingOf(arm, rows, plan.cases)),
    paired,
    round: plan.round,
    modelFaults,
    verdict:
      modelFaults === 0
        ? verdictLineOf(paired)
        : {
            passes: false,
            line:
              `no verdict: ${counted(modelFaults, "answer")} of the model fault (a run on ` +
              `another model than ${MODEL}, or one that reported none) are no outcome of their ` +
              "arm; to ask them again, run with --answers resume on a copy of --out, since a " +
              "resume rewrites its answers and its copy of the skill",
          },
  };
  await writeReport(plan.out, report);
  return report;
}

/**
 * How much of one shape's reading this run measured, in the words the readout prints, so no
 * reader takes a reprint for a measurement: a run that asked nothing says whose numbers these
 * are, and a run that asked some of them says how many it asked and how many it read.
 */
function measuredLines(report: FreshReport): string[] {
  const judgements = report.asked + report.read;
  if (report.asked === 0) {
    return [
      `                  asked the model nothing: all ${judgements} judgements were read from`,
      "                  answers already held, so these numbers are an earlier run's",
    ];
  }
  if (report.read === 0) {
    return [`                  asked the model every one of ${judgements} judgements`];
  }
  return [
    `                  asked the model ${report.asked} of ${judgements} judgements and read ` +
      `${report.read} from answers already held`,
  ];
}

/** One shape's reading, as the readout prints it. */
function shapeLines(report: FreshReport): string[] {
  const lines = [
    `shape ${report.neighbours.padEnd(12)}${SHAPE_SAYS[report.neighbours]}`,
    `                  wall ${Math.round(report.wallMs / 1000)}s`,
    ...measuredLines(report),
  ];
  for (const arm of report.arms) {
    lines.push(
      `  arm ${arm.arm.padEnd(12)}agreement ${num(arm.agreement)} (${arm.agreed} of ` +
        `${arm.cases}) in [${num(arm.interval.lower)}, ${num(arm.interval.upper)}]`,
      `                  decided ${arm.decided}, faults ${arm.faults}, false approvals ` +
        `${arm.falseApprovals}, false requests ${arm.falseRequests}, other ${arm.otherErrors}`,
      `                  model as the agent reports it: ${arm.models.join(", ") || "none"}`
    );
  }
  const paired = report.paired;
  lines.push(
    `  paired          with-skill − no-skill = ${signed(paired.difference)} in ` +
      `${span(paired.interval)}, McNemar exact p ${paired.pValue.toFixed(3)}`,
    `                  over ${paired.counted} cases: both ${paired.bothAgreed}, skill alone ` +
      `${paired.armOnly}, control alone ${paired.otherOnly}, neither ${paired.neither}`,
    `  verdict         ${report.verdict.line}`
  );
  return lines;
}

/**
 * The report as the command prints it: the shape this run made, every other shape the output
 * directory already holds, and the round's own numbers beneath both. Neither shape alone
 * answers the check, so neither is printed alone where the other has been run.
 */
export function reportLines(report: FreshReport, held: FreshShapes = {}): string[] {
  const lines = [
    `cases             ${report.caseIds.length}, the head of the ${SLICE} slice's ${KIND} ` +
      "cases by case id",
    `model asked       ${report.model}`,
    ...shapeLines(report),
  ];
  for (const shape of SHAPES) {
    const other = held[shape];
    if (shape !== report.neighbours && other !== undefined) lines.push(...shapeLines(other));
  }
  const round = report.round;
  if (round !== null) {
    lines.push(
      `round             ${round.skillArm} ${num(round.skillAgreement)} against ` +
        `${round.controlArm} ${num(round.controlAgreement)}, a gain of ` +
        `${num(round.gain)} over ${round.cases} of these cases, read from the round itself`
    );
  }
  lines.push("case ids");
  for (const caseId of report.caseIds) lines.push(`  ${caseId}`);
  return lines;
}

/** One round arm's agreement over the cases of this run, which is what it is compared on. */
function agreementOver(
  arm: RoundArm,
  wanted: ReadonlySet<string>
): { agreed: number; cases: number } {
  const cases = arm.cases.filter(
    (one) => one.slice === SLICE && one.kind === KIND && wanted.has(one.caseId)
  );
  return { agreed: cases.filter((one) => one.agreed).length, cases: cases.length };
}

/** What the round `--round` names measured over these same cases, or why it is not read. */
export interface RoundRead {
  /** The pair's numbers, and null where the round holds no pair to read or a fault stops it. */
  numbers: RoundNumbers | null;
  /**
   * How many judgements of the pair carry the `model` fault, as `readRound` counts them
   * (`faultsByKind`, the last row of each judgement winning): a verdict no record ties to the
   * arm's model, as every row of a round written before rows recorded their served model is.
   * Any such judgement stops the numbers, since a share over it would print a measured zero, and
   * the command says how many there are.
   */
  modelFaults: number;
}

/**
 * What the round `--round` names measured over these same cases: its many-shot arm on this
 * model against its bare arm, read from that round's own rows. `arms` is `readRound` over the
 * round's rows of these cases alone, so each arm's counts are over these cases. No numbers where
 * the round holds no such pair of arms over these cases, in which case nothing is printed:
 * numbers written into this file would be one round's and would be printed as every later
 * round's own. No numbers either where a judgement of that pair carries the `model` fault.
 */
export function roundNumbersOf(arms: readonly RoundArm[], caseIds: readonly string[]): RoundRead {
  // The round names its models with the provider in front, and the agent reports the bare name.
  const onModel = arms.filter(
    (arm) => arm.endpoint === "claude" && (arm.model === MODEL || arm.model.endsWith(`/${MODEL}`))
  );
  const skill = onModel.find((arm) => arm.recipe === ROUND_SKILL_RECIPE);
  const control = onModel.find((arm) => arm.recipe === ROUND_CONTROL_RECIPE);
  if (skill === undefined || control === undefined) return { numbers: null, modelFaults: 0 };
  const modelFaults = (skill.faultsByKind.model ?? 0) + (control.faultsByKind.model ?? 0);
  if (modelFaults > 0) return { numbers: null, modelFaults };
  const wanted = new Set(caseIds);
  const skillRead = agreementOver(skill, wanted);
  const controlRead = agreementOver(control, wanted);
  // A pair read over different cases is no gain over these cases, so it is not printed as one.
  if (skillRead.cases === 0 || skillRead.cases !== controlRead.cases) {
    return { numbers: null, modelFaults: 0 };
  }
  return {
    numbers: {
      skillArm: skill.name,
      skillAgreement: skillRead.agreed / skillRead.cases,
      controlArm: control.name,
      controlAgreement: controlRead.agreed / controlRead.cases,
      gain: (skillRead.agreed - controlRead.agreed) / skillRead.cases,
      cases: skillRead.cases,
    },
    modelFaults: 0,
  };
}

/** The shape a `--neighbours` or a `--shape` names, or a refusal naming the two it may be. */
export function shapeOf(
  value: string | undefined,
  flag: string,
  fallback: Shape,
  usage: string
): Shape {
  if (value === undefined) return fallback;
  const named = value.trim();
  if (SHAPES.includes(named as Shape)) return named as Shape;
  throw new UsageError(`${flag} takes with or without, and not ${named}\n\n${usage}`);
}

/** One shape's report added to the shapes the file holds, replacing that shape's and no other. */
async function writeReport(out: string, report: FreshReport): Promise<void> {
  const shapes: FreshShapes = { ...(await readShapes(out)), [report.neighbours]: report };
  await writeFile(reportPath(out), `${JSON.stringify(shapes, null, 2)}\n`, "utf8");
}

/**
 * Refuses a run into a directory whose `fresh-agent.json` keeps a report over a case this corpus
 * does not hold: the command prints every report the file keeps, and such a case is one the
 * reserve left out (`reserve.ts`), or one from another corpus, which this reader cannot
 * establish is eligible.
 */
export function refuseReportsOutside(
  shapes: FreshShapes,
  corpus: ReadonlyMap<string, CaseRow>,
  out: string
): void {
  for (const [shape, report] of Object.entries(shapes)) {
    const outside = report?.caseIds.filter((caseId) => !corpus.has(caseId)).length ?? 0;
    if (outside > 0) {
      throw new FreshError(
        `${reportPath(out)} keeps the ${shape} report over ${counted(outside, "case")} this ` +
          "corpus does not hold, which the reserve may hold (reserve.ts): move that file aside"
      );
    }
  }
}
