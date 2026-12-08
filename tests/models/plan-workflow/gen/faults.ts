/**
 * The catalog of the planted faults of the plan-workflow model: one entry for each rule of
 * workflow.qnt `RULES`, each refusal of its `refusalFaults` and each action fault (`actionOn`). A
 * module drops one of them by binding workflow.qnt's `DROP` to its name (README.md, "Rules and
 * planted faults"). Each entry gives the property that dropping the fault breaks and the fixture
 * of its tests, or why it breaks none.
 *
 * gen/faults.test.ts holds the catalog to the model: it fails when FAULTS and workflow.qnt name
 * different faults, when a fault names neither a property that workflow.qnt declares nor a reason,
 * when a fault's fixture is no fixture of examples.qnt, and when the fixed-action tests of
 * faults_deep_test.qnt and faults_test.qnt test a fault that breaks no property, check another
 * property than the catalog's, or leave a fault that breaks a property untested.
 */
import { join } from "node:path";

export const MODEL_DIR = join(import.meta.dir, "..");

interface Fault {
  /** The name of the rule, refusal or action, as workflow.qnt spells it. */
  name: string;
  /** The requirements of the root spec that the rule states, and the finding it answers: the first model's (F-A to F-E) or the model's (1 to 9). */
  cites: string;
  /** What the rule requires; the fault drops it. */
  rule: string;
  /** The property of workflow.qnt that the dropped rule breaks: a twin for a property the text breaks. */
  breaks?: string;
  /** Why no property breaks, for a fault without `breaks`. */
  why?: string;
  /**
   * The primary fixture (examples.qnt `FIXTURES`, by name) of the fault's tests: its test in
   * faults_deep_test.qnt starts there (`FIXTURE`). Tests in faults_test.qnt also cover regression plans,
   * checking the same property (the underlying property for a twin).
   * None for a fault whose tests start from plan `early`.
   */
  fixture?: string;
}

export const FAULTS: Fault[] = [
  {
    name: "start-needs",
    cites: "R7",
    rule: "a task starts only when each task it needs passed its last step, after that task's own merge unless it attests it",
    breaks: "startOrder",
    fixture: "early",
  },
  {
    name: "part-parent",
    cites: "R10",
    rule: "a part starts only while its parent runs",
    breaks: "startOrder",
    fixture: "nested",
  },
  {
    name: "part-added",
    cites: "R10, R24",
    rule: "an added part starts only after its sub-owner adds it",
    breaks: "startOrder",
    fixture: "nested-repair",
  },
  {
    name: "agent-free",
    cites: "R6",
    rule: "an agent takes a step or a fix only while it does no other",
    breaks: "oneStepPerAgent",
    fixture: "shared",
  },
  {
    name: "fix-step-order",
    cites: "R7a",
    rule: "no implementation step starts while a fix waits or runs, and no step starts after a fix ends until it returns",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "later-implementation",
  },
  {
    name: "fix-only-push",
    cites: "R7a",
    rule: "no step of a task pushes while its fix runs",
    breaks: "fixAlone",
    fixture: "independent",
  },
  {
    name: "own-pass",
    cites: "R26",
    rule: "an agent that wrote behavior of the judged change cannot pass it",
    why: "v-substitute gives an attesting step a fresh agent where its agent wrote behavior of the change that it judges, before the step starts, and refuse-attester-keyed refuses an attester with an implementer's key",
  },
  {
    name: "return-destination",
    cites: "R7, R24",
    rule: "a failed step names an earlier group of its task, and an attesting step names its failed targets",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "default",
  },
  {
    name: "group-reported",
    cites: "R25",
    rule: "a group settles only after each of its steps reported",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "default",
  },
  {
    name: "default-common-head",
    cites: "R25",
    rule: "the default steps' tester and reviewer pass at one head before the acceptance starts",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "default",
  },
  {
    name: "preserve-done",
    cites: "R7",
    rule: "a Done task neither returns nor stops",
    breaks: "doneStays",
    fixture: "shared-stops",
  },
  {
    name: "rejoin-repaired",
    cites: "R24",
    rule: "an attesting task runs again only after each target it failed passed its implementation again",
    why: "v-confirm-stale runs a stale pass again: the pass of a re-read before the repair goes stale once the repair lands, and runs again at the head that holds it",
  },
  {
    name: "take-offer",
    cites: "R24",
    rule: "an agent takes a head only when Legion told it one",
    breaks: "measureDecreases",
  },
  {
    name: "last-at-head",
    cites: "R7",
    rule: "a task finishes only when its last group read its head",
    why: "no property reads the head that a task's last group read; attestedDone reads the attesters' passes",
  },
  {
    name: "all-attesters",
    cites: "R7, R24, R26",
    rule: "a task finishes only when each step that attests it has a current pass by an agent that wrote none of it",
    breaks: "attestedDone",
    fixture: "after-attester",
  },
  {
    name: "no-open-fix",
    cites: "R7a",
    rule: "a task finishes only when no fix of it waits or runs",
    breaks: "doneStays",
    // Its fixture `shared-part` runs every interleaving so the review's cleanup commit can run while
    // the fix waits and part 1 finishes without merging while part 0 keeps the issue open.
    fixture: "shared-part",
  },
  {
    name: "current-ci",
    cites: "R7, R7a",
    rule: "a task finishes only when CI passed at its head",
    breaks: "completionOnFixtures",
    fixture: "stopped",
  },
  {
    name: "separate-merge",
    cites: "R12",
    rule: "a task that merges by itself goes to its merge, not straight to Done",
    breaks: "mergeOrder",
    fixture: "early-chain",
  },
  {
    name: "merge-needs",
    cites: "R12",
    rule: "a task merges only after each task it needs is Done",
    breaks: "mergeOrder",
    fixture: "early",
  },
  {
    name: "merge-retro",
    cites: "R13",
    rule: "the last step of a task that merges by itself starts the retro with the merger",
    breaks: "oneRetroPerMergeOnFixtures",
    fixture: "stopped",
  },
  {
    name: "parts-done",
    cites: "R10",
    rule: "a sub-owner reports only after each of its parts is Done",
    breaks: "completionOnFixtures",
    fixture: "nested",
  },
  {
    name: "fix-eligible",
    cites: "R7a",
    rule: "a fix starts only for a task whose CI failed after its first implementation step",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "independent",
  },
  {
    name: "fix-once",
    cites: "R7a",
    rule: "one fix starts for each failing check at each head",
    breaks: "oneFixPerHead",
    fixture: "independent",
  },
  {
    name: "fix-drained",
    cites: "R7a",
    rule: "after a fix, its task returns only once no step of the task is active",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "independent",
  },
  {
    name: "ci-notice-once",
    cites: "R7a",
    rule: "Legion tells the owner once for each failing head for which no fix starts",
    why: "no state property counts the owner's notices",
  },
  {
    name: "restart-stopped",
    cites: "R16",
    rule: "only a stopped task restarts",
    breaks: "doneStays",
    fixture: "shared-versions",
  },
  {
    name: "defect-after-last",
    cites: "R22, R23",
    rule: "the retro or the merger reports a defect only for a task at its merge or Done",
    why: "no property reads the phase at which a defect is reported",
  },
  {
    name: "next-change-done",
    cites: "R22",
    rule: "the next change takes a waiting defect only once every task is Done",
    why: "no property reads when the next change takes a defect, and the issue still closes only when every task is Done",
  },
  {
    name: "close-done",
    cites: "R22",
    rule: "the issue closes only when every task is Done",
    breaks: "closeOnlyWhenDone",
    fixture: "stopped",
  },
  {
    name: "close-ci",
    cites: "R22",
    rule: "the issue closes only when CI passed at each task's head",
    why: "current-ci keeps it: each Done task passed CI at its head, and a Done task's head does not change",
  },
  {
    name: "close-no-defect",
    cites: "R22",
    rule: "the issue closes only when no defect waits",
    breaks: "closeOnlyWhenDone",
    fixture: "stopped-defect",
  },
  {
    name: "v-confirm-stale",
    cites: "R7, R13, R24, F-A",
    rule: "a pass that a later write makes stale runs again at the head that holds the write",
    breaks: "completionOnFixtures",
    fixture: "stale",
  },
  {
    name: "v-cleanup-readonly",
    cites: "R24, R26, F-A",
    rule: "a step that runs again with only cleanup commits new to it pushes nothing",
    why: "no property limits a cleanup commit",
  },
  {
    name: "v-substitute",
    cites: "R6, R24, R26",
    rule: "a fresh agent takes an attesting step whose agent wrote behavior of the judged change",
    breaks: "completionOnFixtures",
    fixture: "oldinput",
  },
  {
    name: "v-late-defect",
    cites: "R7, R22, F-C",
    rule: "a later failure of a Done task is a defect of the issue, not a return",
    breaks: "completionOnFixtures",
    fixture: "multitarget",
  },
  {
    name: "v-serialize-joined",
    cites: "R6, R14, F-E",
    rule: "joined steps that share an agent run in turn",
    breaks: "oneStepPerAgent",
    fixture: "serial",
  },
  {
    name: "v-notify-head",
    cites: "R24, F-A",
    rule: "Legion tells every newly attested head",
    breaks: "completionOnFixtures",
    fixture: "early-ci-fail",
  },
  {
    name: "v-adopt-head",
    cites: "R24, F-A",
    rule: "a task that started early takes in each newly attested head of its inputs before it finishes",
    breaks: "attestedMergeOnFixtures",
    fixture: "early-chain-fail",
  },
  {
    name: "v-targets-done",
    cites: "R7, R24, the first model's early-start arm",
    rule: "an external attester's task finishes only after its targets are Done",
    breaks: "completionOnFixtures",
    fixture: "after-attester-ci-fail",
  },
  {
    name: "v2-retro-once",
    cites: "R13, finding 2, INFRA-6542 R5",
    rule: "a task's retro starts once: a later pass of its last step, after GitHub refused the merge, starts the merger alone",
    breaks: "oneRetroPerMergeOnFixtures",
    fixture: "retro-refused",
  },
  {
    name: "v2-ci-stop",
    cites: "R7a, finding 6, INFRA-6542 R5",
    rule: "before the retro and the merge, where no fix can start because the task has no implementation step, Legion stops the task and tells its owner",
    why: "the told owner's new run of the failed job (action-owner-ci) ends the wait that the stop ends: with the rule dropped the task waits at its head with its owner told, and a new run that passes lets it go on",
  },
  {
    name: "v3-return-together",
    cites: "R7, R24, finding 8, INFRA-6542 R5",
    rule: "returns that land on one task are decided together: a failed attestation names the last implementation step at or before the failed step, the task goes back to the earliest step that any of them names, and every later step of the task is reset",
    breaks: "onlyAllowedStartsOnFixtures",
    fixture: "returns-together",
    // The fixture and its twin remain p6031's. returnTogetherReplayTest and its reduced test also break the
    // underlying onlyAllowedStarts on p7056, whose own failed replay has no earlier implementation step.
  },
  {
    name: "v4-return-ends-replay",
    cites: "R7, R24, finding 9, INFRA-6542 R5",
    rule: "a return that lands on a task while a replay of its stale passes is open ends that replay: each replayed step that has not reported goes back to the report it had before, and runs again at the head that holds the rework once the task has passed its last step again",
    breaks: "completionOnFixtures",
    fixture: "returns-together",
  },
  {
    name: "fail-records-verdicts",
    cites: "R7, R24, INFRA-6542 plan v47",
    rule: "a report records its verdict for each target that it attests and that is not done: a failure on each that it fails, and a pass on each other one, so that a report that fails only targets that are done passes its other targets",
    breaks: "completion",
    fixture: "multitarget",
  },
  {
    name: "return-shares-rework",
    cites: "R7a, R24, INFRA-6542 plan v47",
    rule: "every return marks its task as under rework until it passes its last implementation step again: a settle's return by its own step, a return by another task's step, and a fix's first or second way, so that a later return shares that rework",
    breaks: "onlyAllowedStarts",
    fixture: "returns-together",
  },
  {
    name: "rerun-failure-goes-on",
    cites: "R7, R24, INFRA-6542 plan v47",
    rule: "a failure of a step that has no earlier implementation step, in its run again after the task's last step passed, counts as one return of the task, and the task goes on to its next step with the report",
    why: "a property is missing: R2 states nothing of where a task goes after that failure. With the fault, the step runs again at the same head until it passes or its failed reports are spent, and the task still completes (workflow_test.qnt, rerunFailureGoesOnTest, runs the rule on its fixture stale-twice)",
  },
  {
    name: "merger-at-attested",
    cites: "R7, R13, INFRA-6542 plan v47",
    rule: "the last step of a task that merges by itself starts the merger and the retro once each step that attests the task has a current pass at its head, and the merge waits for the finish",
    why: "no property reads when the merger and the retro start: with the fault they start at the finish, as root spec version 37 says, the merge waits for the finish either way, and the task has one retro (v2-retro-once)",
  },
  {
    name: "replay-ended-notice",
    cites: "R24, INFRA-6542 plan v47",
    rule: "where a return ends a replayed step's run (v4-return-ends-replay), Legion tells that step's agent that the run ended and why",
    why: "no property reads which notices Legion gives: noSilentStuck reads only that it gave one, and the notice changes no other state",
  },
  {
    name: "return-waits-fix",
    cites: "R7, R7a, INFRA-6542 plan v47",
    rule: "a return that lands on a task while its fix is open, or ended and not acted on, waits until Legion acts on the end of the fix, as one of the returns of the fix's first way; where the fix pushed, the return shares the fix's own return",
    why: "a property is missing: R2 states nothing of a fix's work that a return drops. With the fault, the return clears the fix and runs the task again from its last implementation step, whose earlier steps passed, and every property holds",
  },
  {
    name: "add-wait-cycle",
    cites: "R10, R14, INFRA-6542 plan v47",
    rule: "Legion reads the waits at each part that a sub-owner adds, and refuses a part whose waits form a cycle with the tasks present: the plan keeps its tasks, the sub-owner is told, and the task of the return stops with its owner told",
    breaks: "completionOnFixtures",
    fixture: "add-cycle",
  },
  {
    name: "version-wait-cycle",
    cites: "R14, R16, INFRA-6542 plan v51",
    rule: "Legion reads the candidate plan's waits when its owner proposes each later version, and refuses a cycle while retaining the accepted plan and its runtime and telling the proposing owner",
    breaks: "completionOnFixtures",
    fixture: "version-cycle",
  },
  {
    name: "version-add-wait-cycle",
    cites: "R14, R16, INFRA-6542 plan v53",
    rule: "a later version that activates an additional reserved task is refused when the candidate's whole current graph has a wait cycle",
    breaks: "completionOnFixtures",
    fixture: "version-add-cycle",
  },
  {
    name: "version-task-editable",
    cites: "R16, INFRA-6542 plan v53",
    rule: "a version changes or removes only waiting or stopped tasks, never running or done tasks",
    breaks: "versionEditable",
    fixture: "version-editable",
  },
  {
    name: "version-task-owner",
    cites: "R16, INFRA-6542 plan v53",
    rule: "a version changes or removes only tasks written by its proposing owner, and only a sub-owner adds its parts",
    breaks: "versionOwned",
    fixture: "version-owner",
  },
  {
    name: "version-references",
    cites: "R14, R16, INFRA-6542 plan v53",
    rule: "a version retains each task that a surviving task names in parent, needs or attests, including the parent of each present part, rather than silently trimming references to a removed task",
    breaks: "versionReferences",
    fixture: "version-reference",
  },
  {
    name: "refuse-cycle",
    cites: "R14",
    rule: "a plan where a task needs itself through other tasks is refused",
    why: "refuse-wait-cycle refuses every plan that this refusal refuses: a cycle of needs is a cycle of waits",
  },
  {
    name: "refuse-needs-part",
    cites: "R14",
    rule: "a plan where a task needs a part of another task, or a task of another level, is refused",
    breaks: "completionOnFixtures",
    fixture: "needs-added-part",
  },
  {
    name: "refuse-steps-and-owner",
    cites: "R14",
    rule: "a plan with a task that has both steps and a sub-owner is refused",
    breaks: "completionOnFixtures",
    fixture: "owner-and-implementation",
  },
  {
    name: "refuse-unattested",
    cites: "R14, R24",
    rule: "a plan with an implementation task that no step attests is refused",
    breaks: "attestedDone",
    fixture: "no-attester",
  },
  {
    name: "refuse-attester-keyed",
    cites: "R14, R24, R26",
    rule: "a plan where a step that attests an implementation task has the key of one of its implementers is refused",
    why: "v-substitute gives the keyed attester a fresh agent",
  },
  {
    name: "refuse-merge-wait",
    cites: "R12, R14",
    rule: "a plan where a step that attests a task that merges by itself needs a task that waits for that merge is refused",
    why: "refuse-wait-cycle refuses every plan that this refusal refuses: such a wait for a merge is a cycle of waits",
  },
  {
    name: "refuse-wait-cycle",
    cites: "R14, F-D",
    rule: "a plan with a cycle of waits among starts, reports, finishes and merges of the tasks that it holds at its start is refused",
    breaks: "completionOnFixtures",
    fixture: "merge-cycle",
  },
  {
    name: "action-subReport",
    cites: "R10",
    rule: "a sub-owner reports its parts' work (the control of the witness didSubReport)",
    breaks: "completionOnFixtures",
    fixture: "nested",
  },
  {
    name: "action-restart",
    cites: "R16",
    rule: "a later version restarts a stopped task (the control of the property restartable)",
    breaks: "restartable",
    fixture: "done-target-restart",
  },
  {
    name: "action-owner-ci",
    cites: "R7a, R2, dispatch://INFRA-6542/comment/6c23f196-ba13-4712-8dfa-e57b02328147",
    rule: "after R7a's notice of a failed check that no fix takes, the told owner runs the job again at the same head, or returns the task to its last implementation step at or before its current position; no return is offered before any implementation step was reached",
    breaks: "completionOnFixtures",
    fixture: "shared-part",
  },
];
