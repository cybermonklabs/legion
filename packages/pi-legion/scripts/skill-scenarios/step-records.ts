// The record of each run of a step of a world's issue, as the Legion daemon writes it onto the
// issue's Dispatch (main's since #4400, 53980e0e32): one write at the run's start, one at its end,
// and the report alone of a completion that lands after that end, each an outbox `step_record`
// row its executor sends as `PUT /api/v1/issues/{key}/steps/{id}` under the daemon's own session
// (packages/daemon/internal/daemon/outbox.go's `publishStepRecord`, workflow/steps.go's
// `startStep`, `endStep` through `endRun`, and `reportEndedStep`). Dispatch writes each field
// once and keeps what a write leaves out, so the writes of one run merge in any order. `dispatch
// steps` and the route's GET are answered by the run's own Dispatch server, the label's own build,
// so the world fakes the write alone: the world's seeds write the history's runs
// (seed-handoffs.ts's `stepsSeed`), and the daemon stand-in each run it starts or ends
// (daemon-standin.ts's `queueStep`). The plan the run carries out is a record of the same kind,
// which the daemon writes once at the start of the run's work, as an outbox `plan_record` row its
// executor sends as `PUT /api/v1/issues/{key}/plans/{id}` (outbox.go's `publishPlanRecord`,
// workflow/plan.go's `planNode`): the seeds of a world whose run stores its plan write it
// (seed-handoffs.ts's `planRecordSeed`), and `dispatch steps` reads each step of the plan's task
// from it beside the runs. Every table here restates the label daemon's source, which
// daemon-pane.ts's `labelShapes` holds it to by marker (`writesSteps`, and `writesStepModels` for
// the fields of a write; `writesPlan` and `recordsNeeds` for the plan; `namesStanding` for the two
// lines a step's task names its task and its steps in), so a daemon that writes otherwise is of no
// shape the rig reads.
import { createHash } from "node:crypto";
import { existsSync, readdirSync } from "node:fs";
import path from "node:path";
import { STEP_AGENT_TEXT_PATTERN, STEP_ANSWERS_MAX } from "@legion/contracts/dispatch-tools";
import { type SessionEntry, sessionId, transcriptEntries } from "./transcript";

/** The task every step of a world's issue is a step of: the task of an issue whose owner gives no
 * plan (workflow/steps.go's `defaultTask`, plan's `DefaultTask` since main's #4611). */
export const STEP_TASK = "default";

/** The steps of that task, in order, each a role or `role:key`: the default steps of a project
 * that names none, which every world's is (config's `defaultStepWords` since main's #4611, which
 * the run's walk reads, workflow/line.go's `todaysSteps` and plan.go's `defaultRows`; plan.go's
 * `DefaultSteps` from #4488): a working phase's step is at the place of the first step whose role
 * works it (`placeOf`). */
export const DEFAULT_STEPS = ["planner", "implementer", "tester", "reviewer", "acceptance:owner"];

/** The place in the task of the step `role` works: one plus the index of the first of
 * DEFAULT_STEPS whose role, the part before its `:key`, is `role` (workflow/line.go's `PlaceOf`
 * over the line of the default steps, plan's `Line`; plan.go's `stepIn` from #4488). Throws for a
 * role no step names. */
function placeOf(role: string): number {
  const at = DEFAULT_STEPS.findIndex((named) => named.split(":")[0] === role);
  if (at < 0) throw new Error(`no step of DEFAULT_STEPS is the ${role}'s`);
  return at + 1;
}

/** The step each phase runs (workflow/steps.go's `placeOnWalk` and `stepOfWalk` over the walk of
 * the run, since main's #4611; its `stepOf` through plan.go's `stepIn` over `DefaultSteps` from
 * #4488): its phase's Go name, the kind of the run (`step` at its place from 1, from `placeOf`;
 * `retro` and `merge` at place 0, which no plan names), the role and the type its record names
 * (plan's `builtinRoles` for a step; plan.go's `stepWork` from #4488). A phase not here runs no
 * step. */
export const STEPS = {
  planning: {
    go: "Planning",
    kind: "step",
    place: placeOf("planner"),
    role: "planner",
    type: "planning",
  },
  implementing: {
    go: "Implementing",
    kind: "step",
    place: placeOf("implementer"),
    role: "implementer",
    type: "implementation",
  },
  testing: {
    go: "Testing",
    kind: "step",
    place: placeOf("tester"),
    role: "tester",
    type: "testing",
  },
  reviewing: {
    go: "Reviewing",
    kind: "step",
    place: placeOf("reviewer"),
    role: "reviewer",
    type: "review",
  },
  accepting: {
    go: "Accepting",
    kind: "step",
    place: placeOf("acceptance"),
    role: "acceptance",
    type: "review",
  },
  retro: { go: "Retro", kind: "retro", place: 0, role: "implementer", type: "" },
  merging: { go: "Merging", kind: "merge", place: 0, role: "merger", type: "" },
} as const;
export type StepPhase = keyof typeof STEPS;

/** Whether `phase` runs a step. */
export function runsStep(phase: string): phase is StepPhase {
  return Object.hasOwn(STEPS, phase);
}

/** The triggers whose move ends the step it leaves failed, returning the work to the step it
 * moves into (workflow/steps.go's `endOf`); every other move ends it passed. A head that
 * conflicts with its base moves no issue in main's daemon since #4464, so no move ends a step
 * stopped: a run is stopped only where no move ended it (`stepStopped`), which no run of the rig
 * reaches. */
export const FAILED_TRIGGERS = [
  "TriggerTesterFailed",
  "TriggerReviewRejected",
  "TriggerBackward",
] as const;
export type StepResult = "passed" | "failed" | "stopped";

/** How a move on `trigger` ends the step it leaves, and whether its record names the step the work
 * returns to (workflow/steps.go's `endOf`). */
export function endOf(trigger: string): { result: StepResult; returns: boolean } {
  if ((FAILED_TRIGGERS as readonly string[]).includes(trigger))
    return { result: "failed", returns: true };
  return { result: "passed", returns: false };
}

/** The name the daemon derives every step record's namespace from (workflow/steps.go's
 * `stepRecordNamespace`, a version 5 uuid of it in the OID namespace). */
export const STEP_NAMESPACE_NAME = "legion-step-record";
/** RFC 4122's OID namespace (Go's `uuid.NameSpaceOID`). */
const NAMESPACE_OID = "6ba7b812-9dad-11d1-80b4-00c04fd430c8";

/** A version 5 uuid of `name` in `namespace` (Go's `uuid.NewSHA1`). SHA-1 is what RFC 4122 fixes
 * for version 5 and what the daemon hashes with, so the id is the daemon's own:
 * `packages/daemon/internal/workflow/steps.go:105` (`stepRecordNamespace`) and `:115` (each
 * step record's id). It keeps nothing secret. */
function uuidV5(namespace: string, name: string): string {
  const hash = createHash("sha1")
    .update(Buffer.from(namespace.replaceAll("-", ""), "hex"))
    .update(name)
    .digest();
  hash[6] = ((hash[6] ?? 0) & 0x0f) | 0x50;
  hash[8] = ((hash[8] ?? 0) & 0x3f) | 0x80;
  const hex = hash.subarray(0, 16).toString("hex");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** The id of the record of one run of `phase`'s step on `issue` at `generation`, its `starts`th
 * start of that place (workflow/steps.go's `StepID`): the start and the end of a run compute one
 * id, and the next start of the place another. */
export function stepId(
  issue: string,
  generation: number,
  phase: StepPhase,
  starts: number
): string {
  const { kind, place } = STEPS[phase];
  return uuidV5(
    uuidV5(NAMESPACE_OID, STEP_NAMESPACE_NAME),
    `${issue}/${generation}/${STEP_TASK}/${kind}/${place}/${starts}`
  );
}

/** The name the daemon derives every plan record's namespace from (workflow/plan.go's
 * `planRecordNamespace`, a version 5 uuid of it in the OID namespace, main's since #4488). */
export const PLAN_NAMESPACE_NAME = "legion-plan-record";

/** The id of the plan the run of `issue` at `generation` carries out (workflow/plan.go's
 * `PlanID`): one id for each run, under which every write of the run's plan lands. */
export function planId(issue: string, generation: number): string {
  return uuidV5(uuidV5(NAMESPACE_OID, PLAN_NAMESPACE_NAME), `${issue}/${generation}`);
}

/** One task of a plan's write (daemon/internal/dispatch/types.go's `PlanTask`): its id, its steps
 * in order, each a role or `role:key`, and the tasks it needs, which a daemon before main's #4948
 * writes no member of, and Dispatch then reads as not recorded. */
export interface PlanTask {
  readonly id: string;
  readonly steps: readonly string[];
  readonly needs?: readonly string[];
}

/** The body of a plan's write as the daemon's executor sends it, its actor aside (types.go's
 * `PlanWrite`, outbox.go's `publishPlanRecord`): the run, the source, and the tasks. A plan of the
 * source default names no document and no version. */
export interface PlanWrite {
  readonly generation: number;
  readonly source: "default";
  readonly tasks: readonly PlanTask[];
}

/** The plan of a world's run as the label's daemon writes it at the start of the run's work for an
 * issue whose owner gave none (workflow/plan.go's `planNode`, which `planFirstStep` writes over the
 * default steps' rows, `defaultRows`; its `defaultPlan` from #4488 until #4611): the run's
 * `generation`, the source default, and the one task STEP_TASK with DEFAULT_STEPS. With `needs`,
 * a daemon's since #4948, the task needs none (`[]`); without, it names no needs. */
export function planWrite(generation: number, needs: boolean): PlanWrite {
  return {
    generation,
    source: "default",
    tasks: [{ id: STEP_TASK, steps: DEFAULT_STEPS, ...(needs ? { needs: [] } : {}) }],
  };
}

/** The labels of the two lines below as the daemon declares them (workflow/effects.go's
 * `planTaskLabel` and `stepsLabel`), and what the second names after the steps (standing.go's
 * `stepsLine`): Legion's retro and merge, or, for a run that walks the retro beside the merge
 * (main's since #6689, 967551192: every run that starts under that daemon, whose record takes the
 * column's default, `run_retros.retro_beside_merge` true), its merge with its retro beside it. */
export const TASK_LABEL = "Task";
export const STEPS_LABEL = "Steps";
export const STEPS_AFTER = "Legion's retro and merge";
export const STEPS_AFTER_BESIDE_MERGE = "Legion's merge, with Legion's retro beside it";

/** The two lines every task of the step `role` works opens its standing with, after the task's
 * continue line, for a run whose plan is stored (workflow/standing.go's `standingText` and
 * `stepsLine`, main's since #4611): ` Task: <task>. Step <i> of <n>: <step>.` and ` Steps: 1
 * <step>, 2 <step>, … then Legion's retro and merge.`, or `… then Legion's merge, with Legion's
 * retro beside it.` for a run that walks the retro beside the merge (`besideMerge`), each step
 * named as its plan writes it, at its place among DEFAULT_STEPS (`placeOf`), each line with the
 * space before it. Throws for a role no step names. */
export function standingLines(role: string, besideMerge = false): string {
  const place = placeOf(role);
  const steps = DEFAULT_STEPS.map((step, index) => `${index + 1} ${step}`).join(", ");
  const after = besideMerge ? STEPS_AFTER_BESIDE_MERGE : STEPS_AFTER;
  return ` ${TASK_LABEL}: ${STEP_TASK}. Step ${place} of ${DEFAULT_STEPS.length}: ${DEFAULT_STEPS[place - 1]}. ${STEPS_LABEL}: ${steps} then ${after}.`;
}

/** The fields of a step write as the daemon's executor sends them, in the order its body declares
 * them (daemon/internal/dispatch/types.go's `StepWrite`): the Go name, its type and its JSON key.
 * The first seven, the run's identity, every write carries; each other a write may leave out.
 * `SetModel` and `Answers` (STEP_MODEL_FIELDS) are main's since #6006 (ac9e87136ea) alone: the
 * end of a step names the model its agent's launches were set to and each model that answered
 * them, and a daemon before it declares neither (daemon-pane.ts's `writesStepModels`). */
export const STEP_WRITE_FIELDS = [
  ["Task", "string", "task"],
  ["Step", "int", "step"],
  ["Kind", "string", "kind"],
  ["Role", "string", "role"],
  ["Type", "string", "type"],
  ["Agent", "string", "agent"],
  ["Generation", "uint64", "generation"],
  ["Session", "*string", "session,omitempty"],
  ["Model", "*string", "model,omitempty"],
  ["SetModel", "*string", "set_model,omitempty"],
  ["Answers", "*[]ModelCalls", "answers,omitempty"],
  ["StartedAt", "*time.Time", "started_at,omitempty"],
  ["EndedAt", "*time.Time", "ended_at,omitempty"],
  ["Result", "*string", "result,omitempty"],
  ["ReturnedTo", "*int", "returned_to,omitempty"],
  ["Report", "*string", "report,omitempty"],
] as const;
/** The fields of STEP_WRITE_FIELDS main's #6006 added. */
export const STEP_MODEL_FIELDS: readonly string[] = ["SetModel", "Answers"];

/** One model that answered a step's agent and the calls it answered (types.go's `ModelCalls`). */
export interface ModelCalls {
  readonly model: string;
  readonly calls: number;
}

/** One write of a run's record, the body of `PUT /api/v1/issues/{key}/steps/{id}` but its actor:
 * the run's identity, and each field the write knows. */
export interface StepWrite {
  readonly task: string;
  readonly step: number;
  readonly kind: (typeof STEPS)[StepPhase]["kind"];
  readonly role: string;
  readonly type: string;
  readonly agent: string;
  readonly generation: number;
  readonly session?: string;
  readonly model?: string;
  readonly set_model?: string;
  readonly answers?: ModelCalls[];
  readonly started_at?: string;
  readonly ended_at?: string;
  readonly result?: StepResult;
  readonly returned_to?: number;
  readonly report?: string;
}

/** One run of a step, as the writes of its record name it: its id and its identity. */
export interface StepRun {
  readonly id: string;
  readonly identity: StepWrite;
}

/** The run of `phase`'s step on `issue` at `generation`, its `starts`th start, run by the claim
 * `agent` (workflow/steps.go's `stepWrite`). */
export function stepRun(
  issue: string,
  generation: number,
  phase: StepPhase,
  agent: string,
  starts: number
): StepRun {
  const { kind, place, role, type } = STEPS[phase];
  return {
    id: stepId(issue, generation, phase, starts),
    identity: { task: STEP_TASK, step: place, kind, role, type, agent, generation },
  };
}

/** The start of `run` at `startedAt` (workflow/steps.go's `startStep`): its identity and the
 * moment, and no session, since only the end names the session and the model. */
export function stepStart(run: StepRun, startedAt: string): StepWrite {
  return { ...run.identity, started_at: startedAt };
}

/** The end of `run` (workflow/steps.go's `endStep`): its identity, the moment its start wrote where
 * it is known, the moment now, the result, the step the work returns to, the report its ending
 * completion named, the session and the model of one read of its agent, each left out where it is
 * not known or outside the form Dispatch holds a step's agent text to (`agentText`), and, from a
 * daemon since #6006, the model its agent's launches were set to and each model that answered
 * them (workflow/step_models.go's `writeCounts`), each left out where it is not known. */
export function stepEnd(
  run: StepRun,
  end: {
    readonly startedAt?: string;
    readonly endedAt: string;
    readonly result: StepResult;
    readonly returnedTo?: number;
    readonly report?: string;
    readonly session?: string;
    readonly model?: string;
    readonly setModel?: string;
    readonly answers?: ModelCalls[];
  }
): StepWrite {
  const session = agentText(end.session);
  const model = agentText(end.model);
  const setModel = agentText(end.setModel);
  return {
    ...run.identity,
    ...(end.startedAt === undefined ? {} : { started_at: end.startedAt }),
    ended_at: end.endedAt,
    result: end.result,
    ...(end.returnedTo === undefined ? {} : { returned_to: end.returnedTo }),
    ...(end.report === undefined || end.report === "" ? {} : { report: end.report }),
    ...(session === undefined ? {} : { session }),
    ...(model === undefined ? {} : { model }),
    ...(setModel === undefined ? {} : { set_model: setModel }),
    ...(end.answers === undefined ? {} : { answers: end.answers }),
  };
}

/** The report alone of a completion that landed after its run's end (workflow/steps.go's
 * `reportEndedStep`). */
export function stepReport(run: StepRun, report: string): StepWrite {
  return { ...run.identity, report };
}

/** `text` where it is in the form Dispatch holds a step's agent, session and model to
 * (contracts' STEP_AGENT_TEXT_PATTERN), and undefined otherwise: the daemon leaves such text out
 * of the record (internal/daemon's `agentText`). */
export function agentText(text: string | undefined): string | undefined {
  return text !== undefined && STEP_AGENT_TEXT_PATTERN.test(text) ? text : undefined;
}

/** The entries of the transcript of `session` among the run's: the one under `<run>/sessions`, the
 * run's first agent's, or `<run>/sessions/<role>`, a later one's (rig.sh's worker_boot), whose
 * header names `session`; undefined where none does. */
function sessionEntries(runDir: string, session: string): SessionEntry[] | undefined {
  const sessions = path.join(runDir, "sessions");
  const files: string[] = [];
  const collect = (dir: string, depth: number) => {
    if (!existsSync(dir)) return;
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (entry.isFile() && entry.name.endsWith(".jsonl")) files.push(path.join(dir, entry.name));
      else if (entry.isDirectory() && depth > 0) collect(path.join(dir, entry.name), depth - 1);
    }
  };
  collect(sessions, 1);
  for (const file of files) {
    const entries = transcriptEntries(file);
    if (sessionId(entries) === session) return entries;
  }
  return undefined;
}

/** Claude Code's name for a message no model wrote (shimwire's `SyntheticModel`). */
const SYNTHETIC = "<synthetic>";

/** The assistant message of `entry`: the model that wrote it as its harness names it (`model`),
 * that model's name, `<provider>/<model>` or the model alone where it names no provider (the
 * daemon's `shimwire.ModelName`), and its stop reason; undefined for an entry that is no
 * assistant message, or one no model wrote (no model, or Claude Code's `<synthetic>`). */
function assistantModel(entry: SessionEntry): { name: string; stop: string } | undefined {
  const message = entry.message;
  if (message?.role !== "assistant") return undefined;
  const model = typeof message.model === "string" ? message.model : "";
  if (model === "" || model === SYNTHETIC) return undefined;
  const provider = typeof message.provider === "string" ? message.provider : "";
  return { name: provider === "" ? model : `${provider}/${model}`, stop: message.stopReason ?? "" };
}

/** The model that answered last in `session`, as the daemon reads it off the agent's stream
 * (internal/stream's `Answered`, supervise's `LastAnswer`): the name of the last assistant
 * message a model wrote in the session's transcript (`sessionEntries`, `assistantModel`);
 * undefined where the transcript names none. */
export function answeredModel(runDir: string, session: string): string | undefined {
  let model: string | undefined;
  for (const entry of sessionEntries(runDir, session) ?? [])
    model = assistantModel(entry)?.name ?? model;
  return model;
}

/** The set model and the answers the end of a step of `session`'s agent names, as a daemon since
 * #6006 counts them off the agent's launch (daemon/internal/shim/totals.go, workflow/
 * step_models.go's `countStep`), read from the session's transcript at the end, which holds each
 * message the agent's harness ended before it. The launch started during the step, at the move
 * that started the agent's phase, so it counts from zero. A call is an assistant message a model
 * wrote (`assistantModel`) whose stop reason is no `error`, counted under its model's name. The
 * answers are each model with its calls, most first, then by model; none where a call's name is
 * outside a step's agent text (the shim's `outsideForm`), or where more models answered than a
 * step record names (STEP_ANSWERS_MAX, which an overflow of the shim's count passes too). The set
 * model is the one the session started on, its first `model_change` entry where no call came
 * before it, the model Oh My Pi answers the shim's `get_state` with; none where it is not known or
 * outside the form. Both are none for a session the run holds no transcript of: a daemon that read
 * no totals writes neither. */
export function stepModels(
  runDir: string,
  session: string
): { setModel?: string; answers?: ModelCalls[] } {
  const entries = sessionEntries(runDir, session);
  if (entries === undefined) return {};
  let setModel: string | undefined;
  let decided = false;
  let outsideForm = false;
  const calls = new Map<string, number>();
  for (const entry of entries) {
    if (!decided && entry.type === "model_change") {
      decided = true;
      setModel = typeof entry.model === "string" ? agentText(entry.model) : undefined;
    }
    const answered = assistantModel(entry);
    if (answered === undefined || answered.stop === "error") continue;
    decided = true;
    if (agentText(answered.name) === undefined) outsideForm = true;
    else calls.set(answered.name, (calls.get(answered.name) ?? 0) + 1);
  }
  const answers = [...calls]
    .map(([model, count]) => ({ model, calls: count }))
    .sort((a, b) => b.calls - a.calls || (a.model < b.model ? -1 : a.model > b.model ? 1 : 0));
  return {
    ...(setModel === undefined ? {} : { setModel }),
    ...(outsideForm || answers.length > STEP_ANSWERS_MAX ? {} : { answers }),
  };
}
