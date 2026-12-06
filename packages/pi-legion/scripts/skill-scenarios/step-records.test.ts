import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { STEP_ANSWERS_MAX } from "@legion/contracts/dispatch-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  answeredModel,
  endOf,
  planId,
  planWrite,
  standingLines,
  stepEnd,
  stepId,
  stepModels,
  stepReport,
  stepRun,
  stepStart,
} from "./step-records";

// The run directories of the model rows, reserved at module scope: `temporaryDirectory` registers
// the hook that makes each, and a hook cannot be registered from inside a test.
const run = temporaryDirectory("step-model", { real: true });
const counted = temporaryDirectory("step-counts", { real: true });

// The ids the label's daemon derives for a run's record (workflow/steps.go's `StepID`), as Go's
// `uuid.NewSHA1` computed them on 2026-11-19 for these runs. Catches: an id derived otherwise,
// under which the stand-in's end of a run and the seeds' start of it are two records, and
// `dispatch steps` lists a run twice, once with no end.
test("a run's record id is the one the daemon derives, its start and its end one id", () => {
  expect(stepId("LWEVAL-1", 1, "testing", 1)).toBe("c0e108ee-c6f2-54a6-a726-4cf6c98c1b84");
  expect(stepId("LWEVAL-1", 1, "implementing", 2)).toBe("e54a19bf-3ee5-5a28-a80c-615f80ab294d");
  expect(stepId("WID-1", 1, "merging", 1)).toBe("24bb1175-0530-55cb-afa2-4794b9754bf1");
});

// Catches: a write that carries a field the daemon's write of that kind does not (a session at
// the start, which only the end names), leaves out the run's identity, ends a move with another
// result than the table's, or sends text Dispatch refuses the whole record over.
test("the start, the end and the late report carry the fields the daemon's writes carry", () => {
  const run = stepRun("LWEVAL-1", 1, "testing", "legion-skills1-lweval-1-tester", 1);
  const identity = {
    task: "default",
    step: 3,
    kind: "step" as const,
    role: "tester",
    type: "testing",
    agent: "legion-skills1-lweval-1-tester",
    generation: 1,
  };
  expect(run).toEqual({ id: "c0e108ee-c6f2-54a6-a726-4cf6c98c1b84", identity });
  expect(stepStart(run, "2026-11-19T10:00:00.000Z")).toEqual({
    ...identity,
    started_at: "2026-11-19T10:00:00.000Z",
  });
  expect(endOf("TriggerBackward")).toEqual({ result: "failed", returns: true });
  expect(endOf("TriggerReviewRejected")).toEqual({ result: "failed", returns: true });
  expect(endOf("TriggerReviewApproved")).toEqual({ result: "passed", returns: false });
  expect(
    stepEnd(run, {
      startedAt: "2026-11-19T10:00:00.000Z",
      endedAt: "2026-11-19T10:05:00.000Z",
      result: "failed",
      returnedTo: 2,
      report: "h-test",
      session: "01a0f2cc",
      model: "anthropic/claude-opus-4-8",
    })
  ).toEqual({
    ...identity,
    started_at: "2026-11-19T10:00:00.000Z",
    ended_at: "2026-11-19T10:05:00.000Z",
    result: "failed",
    returned_to: 2,
    report: "h-test",
    session: "01a0f2cc",
    model: "anthropic/claude-opus-4-8",
  });
  // Text outside the form of a step's agent text is left out, as the daemon leaves it out.
  expect(
    stepEnd(run, {
      endedAt: "2026-11-19T10:05:00.000Z",
      result: "passed",
      session: "a session",
      model: "",
    })
  ).toEqual({ ...identity, ended_at: "2026-11-19T10:05:00.000Z", result: "passed" });
  expect(stepReport(run, "h-test")).toEqual({ ...identity, report: "h-test" });
});

// Catches: a model read off another session's transcript, a message no model wrote read as one,
// and a model named without its provider.
test("the model of a session is the last its own transcript's assistant messages name", () => {
  const write = (file: string, session: string, models: [string, string][]) => {
    mkdirSync(path.dirname(file), { recursive: true });
    writeFileSync(
      file,
      [
        JSON.stringify({ type: "session", id: session }),
        ...models.map(([provider, model]) =>
          JSON.stringify({ type: "message", message: { role: "assistant", provider, model } })
        ),
        JSON.stringify({ type: "message", message: { role: "user" } }),
      ].join("\n")
    );
  };
  write(path.join(run, "sessions", "a.jsonl"), "first", [["anthropic", "claude-opus-4-8"]]);
  write(path.join(run, "sessions", "reviewer", "b.jsonl"), "second", [
    ["anthropic", "claude-opus-4-8"],
    ["gateway", "claude-sonnet-5"],
    ["", "<synthetic>"],
  ]);
  expect(answeredModel(run, "first")).toBe("anthropic/claude-opus-4-8");
  expect(answeredModel(run, "second")).toBe("gateway/claude-sonnet-5");
  expect(answeredModel(run, "third")).toBeUndefined();
});

// Catches: an end that leaves out the set model or the answers a daemon since #6006 names, or
// sends a set model Dispatch refuses the whole record over.
test("the end carries its set model and answers, a set model outside the form left out", () => {
  const run = stepRun("LWEVAL-1", 1, "testing", "legion-skills1-lweval-1-tester", 1);
  const answers = [{ model: "anthropic/claude-opus-4-8", calls: 3 }];
  const end = { endedAt: "2026-11-28T10:05:00.000Z", result: "passed" as const };
  expect(stepEnd(run, { ...end, setModel: "anthropic/claude-opus-4-8", answers })).toEqual({
    ...run.identity,
    ended_at: "2026-11-28T10:05:00.000Z",
    result: "passed",
    set_model: "anthropic/claude-opus-4-8",
    answers,
  });
  expect(stepEnd(run, { ...end, setModel: "a model", answers: [] })).toEqual({
    ...run.identity,
    ended_at: "2026-11-28T10:05:00.000Z",
    result: "passed",
    answers: [],
  });
});

// The calls the daemon since #6006 counts off an agent's launch (shim/totals.go, workflow/
// step_models.go's `countStep`), read off the session's transcript. Catches: a call counted that
// the shim does not count (an error's stop, `<synthetic>`, a user's message), another session's
// calls counted, answers out of the daemon's order (most calls first, then by model), answers
// written where the daemon writes none (a name outside the form, more models than a record
// names), a set model read off a later change or a call, and a set model or answers named for a
// session the run holds no transcript of.
test("a session's set model and answers are the ones its transcript gives the daemon's count", () => {
  const write = (name: string, session: string, entries: object[]) => {
    mkdirSync(path.join(counted, "sessions"), { recursive: true });
    writeFileSync(
      path.join(counted, "sessions", `${name}.jsonl`),
      [{ type: "session", id: session }, ...entries]
        .map((entry) => JSON.stringify(entry))
        .join("\n")
    );
  };
  const set = (model: string) => ({ type: "model_change", model });
  const call = (provider: string, model: string, stopReason = "stop") => ({
    type: "message",
    message: { role: "assistant", provider, model, stopReason },
  });
  write("counted", "counted", [
    set("anthropic/claude-opus-4-8"),
    { type: "message", message: { role: "user" } },
    call("anthropic", "claude-opus-4-8"),
    call("gateway", "claude-sonnet-5"),
    call("anthropic", "claude-opus-4-8"),
    call("anthropic", "claude-opus-4-8", "error"),
    call("", "<synthetic>"),
    call("anthropic", "claude-haiku-4"),
    set("gateway/claude-sonnet-5"),
    call("anthropic", "claude-opus-4-8"),
  ]);
  write("silent", "silent", [set("anthropic/claude-opus-4-8")]);
  write("late", "late", [call("anthropic", "claude-opus-4-8"), set("anthropic/claude-opus-4-8")]);
  write("outside", "outside", [set("anthropic/claude-opus-4-8"), call("a", "b c")]);
  write(
    "many",
    "many",
    Array.from({ length: STEP_ANSWERS_MAX + 1 }, (_, n) => call("anthropic", `model-${n}`))
  );
  expect(stepModels(counted, "counted")).toEqual({
    setModel: "anthropic/claude-opus-4-8",
    answers: [
      { model: "anthropic/claude-opus-4-8", calls: 3 },
      { model: "anthropic/claude-haiku-4", calls: 1 },
      { model: "gateway/claude-sonnet-5", calls: 1 },
    ],
  });
  expect(stepModels(counted, "silent")).toEqual({
    setModel: "anthropic/claude-opus-4-8",
    answers: [],
  });
  expect(stepModels(counted, "late")).toEqual({
    answers: [{ model: "anthropic/claude-opus-4-8", calls: 1 }],
  });
  expect(stepModels(counted, "outside")).toEqual({ setModel: "anthropic/claude-opus-4-8" });
  expect(stepModels(counted, "many")).toEqual({});
  expect(stepModels(counted, "none")).toEqual({});
});

// The id the label's daemon derives for the plan a run carries out (workflow/plan.go's `PlanID`),
// as this checkout's daemon computed it on 2026-11-30 (`workflow.PlanID`, run through `go run
// -overlay` in packages/daemon). Catches: a plan written under an id of the rig's own, which the
// daemon would write again as a second plan of the run.
test("a run's plan id is the one the daemon derives, one for each run", () => {
  expect(planId("WID-1", 1)).toBe("b7120e5d-6014-5976-ab47-821d00fb84e5");
  expect(planId("WID-1", 2)).toBe("d6373421-12b7-5f1a-8979-92647ae9234d");
  expect(planId("LWEVAL-1", 1)).toBe("b52c3745-58f3-5974-93f4-7c582bc8b8f3");
  expect(planId("LWEVAL-1", 2)).toBe("5f6bb4c8-dc86-563e-86cb-b7783439e60c");
});

// The plan the daemon writes at the start of a run's work for an issue whose owner gave none
// (workflow/plan.go's `planNode`): the source default, no document, and the one task default with
// the default steps, its needs `[]` where the daemon records them (main's since #4948) and no
// member where it does not. Catches: a plan of other steps, which `dispatch steps` would print
// as the task the run does not walk, and needs the label's daemon never wrote.
test("the plan of a world's run is the task default of the default steps, with needs where the daemon writes them", () => {
  const steps = ["planner", "implementer", "tester", "reviewer", "acceptance:owner"];
  expect(planWrite(1, true)).toEqual({
    generation: 1,
    source: "default",
    tasks: [{ id: "default", steps, needs: [] }],
  });
  expect(planWrite(1, false)).toEqual({
    generation: 1,
    source: "default",
    tasks: [{ id: "default", steps }],
  });
  expect("needs" in (planWrite(1, false).tasks[0] ?? {})).toBe(false);
});

// The two lines the daemon opens a step's task's standing with for a run whose plan is stored
// (workflow/standing.go's `standingText` and `stepsLine`, `Step %d of %d: %s.` and `%d %s` joined
// by `, ` before ` then Legion's retro and merge.`, or ` then Legion's merge, with Legion's retro
// beside it.` for a run that walks the retro beside the merge, main's since #6689), for the
// default steps, each step at its own place: the reviewer's is the architect's ruling's `Task:
// default. Step 4 of 5: reviewer.` (dispatch://INFRA-764/comment/b081a904-6561-4488-95b9-39775ef04e3a).
// Catches: a task that names another place, another count of steps, a step by its role alone
// (`acceptance` for `acceptance:owner`), no end of the steps or the end of the other line.
test("a step's task names its task, its step and every step, as the daemon's standing writes them", () => {
  const steps = " Steps: 1 planner, 2 implementer, 3 tester, 4 reviewer, 5 acceptance:owner then";
  const retroAndMerge = `${steps} Legion's retro and merge.`;
  expect(standingLines("reviewer")).toBe(` Task: default. Step 4 of 5: reviewer.${retroAndMerge}`);
  expect(standingLines("implementer")).toBe(
    ` Task: default. Step 2 of 5: implementer.${retroAndMerge}`
  );
  expect(standingLines("tester", false)).toBe(
    ` Task: default. Step 3 of 5: tester.${retroAndMerge}`
  );
  expect(standingLines("acceptance")).toBe(
    ` Task: default. Step 5 of 5: acceptance:owner.${retroAndMerge}`
  );
  expect(standingLines("reviewer", true)).toBe(
    ` Task: default. Step 4 of 5: reviewer.${steps} Legion's merge, with Legion's retro beside it.`
  );
  expect(() => standingLines("merger")).toThrow("no step of DEFAULT_STEPS is the merger's");
});
