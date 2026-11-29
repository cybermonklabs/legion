/**
 * The planted faults of the plan-workflow model (tests/models/manifest.json): one patch
 * faults/<name>.patch for each rule of workflow.qnt `RULES`, each refusal of its `refusalFaults` and
 * each action fault. A patch sets `DROP` of drop.qnt to the fault's name, and every main module
 * binds workflow.qnt's `DROP` to it, so the patched model drops that one rule, refusal or action.
 * It sets `FOCUS` to the fixture of the fault's test (FIXTURE_OF), so that the patched model starts
 * only there and a check stops at the first run that breaks the property; "" for a fault with none.
 *
 *   bun tests/models/plan-workflow/gen/faults.ts write [<out dir>]
 *     writes faults/<name>.patch for each fault of FAULTS; into <out dir> when one is given.
 *
 * gen/faults.test.ts fails when a committed patch differs from the script's output, when FAULTS
 * and workflow.qnt name different faults, when FIXTURE_OF names a fault or a fixture that does not
 * exist, and when the manifest's faults are not the faults of FAULTS that break a property that
 * the ci simulation reaches.
 */
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";

export const MODEL_DIR = join(import.meta.dir, "..");
export const FAULTS_DIR = join(MODEL_DIR, "faults");

/** drop.qnt, as a path of the repository: the patches apply with `-p1` from its root. */
export const DROP_PATH = "tests/models/plan-workflow/drop.qnt";
const DROP_LINES = ['  pure val DROP = ""', '  pure val FOCUS = ""'];

/** The fixture (examples.qnt `FIXTURES`, by name) of each fault's test in faults_test.qnt. */
export const FIXTURE_OF: Record<string, string> = {
  "start-needs": "early",
  "part-parent": "nested",
  "part-added": "nested-repair",
  "agent-free": "shared",
  "fix-step-order": "review-by-implementer",
  "fix-only-push": "independent",
  "own-pass": "ineligible",
  "return-destination": "default",
  "group-reported": "default",
  "default-common-head": "default",
  "preserve-done": "stopped-by-owner",
  "rejoin-repaired": "late-return",
  "all-attesters": "after-attester",
  "early-inputs": "early-chain",
  "no-open-fix": "shared-implementer",
  "current-ci": "stopped",
  "separate-merge": "early-chain",
  "merge-needs": "early",
  "merge-retro": "stopped",
  "parts-done": "nested",
  "fix-eligible": "independent",
  "fix-once": "independent",
  "fix-drained": "independent",
  "restart-stopped": "shared-versions",
  "close-done": "stopped",
  "close-no-defect": "stopped-by-owner",
  "v-confirm-stale": "stale-variant",
  "v-substitute": "oldinput-variant",
  "v-late-defect": "multitarget-variant",
  "v-serialize-joined": "serial-variant",
  "v-notify-head": "early-variant",
  "v-adopt-head": "early-chain-variant",
  "v-targets-done": "after-attester-variant",
  "refuse-cycle": "plain-cycle",
  "refuse-needs-part": "needs-part",
  "refuse-steps-and-owner": "owner-and-implementation",
  "refuse-unattested": "no-attester",
  "refuse-attester-keyed": "both-author",
  "refuse-merge-wait": "refused-merge",
  "refuse-wait-cycle": "merge-cycle-variant",
  "action-subReport": "nested",
};

export interface Fault {
  /** The name of the rule, refusal or action, as workflow.qnt spells it. */
  name: string;
  /** The requirements of the root spec that the rule states, or the variant's finding. */
  cites: string;
  /** What the rule requires; the fault drops it. */
  rule: string;
  /** The manifest property that the dropped rule breaks: a twin for a property the text breaks. */
  breaks?: string;
  /** Why no property breaks, for a fault without `breaks`; it stays out of the manifest. */
  why?: string;
  /**
   * Why random runs of the ci simulation do not reach the break, for a fault with `breaks` that
   * faults_test.qnt shows by fixed actions; it stays out of the manifest.
   */
  unreached?: string;
}

export const FAULTS: Fault[] = [
  {
    name: "start-needs",
    cites: "R7",
    rule: "a task starts only when each task it needs passed its last step, after that task's own merge unless it attests it",
    breaks: "startOrder",
  },
  {
    name: "part-parent",
    cites: "R10",
    rule: "a part starts only while its parent runs",
    breaks: "startOrder",
  },
  {
    name: "part-added",
    cites: "R10, R24",
    rule: "an added part starts only after its sub-owner adds it",
    breaks: "startOrder",
  },
  {
    name: "agent-free",
    cites: "R6",
    rule: "an agent takes a step or a fix only while it does no other",
    breaks: "oneStepPerAgent",
  },
  {
    name: "fix-step-order",
    cites: "R7a",
    rule: "no implementation step starts while a fix waits or runs, and no step starts after a fix ends until it returns",
    breaks: "onlyAllowedStartsOnFixtures",
  },
  {
    name: "fix-only-push",
    cites: "R7a",
    rule: "no step of a task pushes while its fix runs",
    breaks: "fixAlone",
  },
  {
    name: "own-pass",
    cites: "R26",
    rule: "an agent that wrote behavior of the judged change cannot pass it",
    breaks: "noOwnPass",
  },
  {
    name: "return-destination",
    cites: "R7, R24",
    rule: "a failed step names an earlier group of its task, and an attesting step names its failed targets",
    breaks: "onlyAllowedStartsOnFixtures",
  },
  {
    name: "group-reported",
    cites: "R25",
    rule: "a group settles only after each of its steps reported",
    breaks: "onlyAllowedStartsOnFixtures",
  },
  {
    name: "default-common-head",
    cites: "R25",
    rule: "the default steps' tester and reviewer pass at one head before the acceptance starts",
    breaks: "onlyAllowedStartsOnFixtures",
  },
  {
    name: "preserve-done",
    cites: "R7",
    rule: "a Done task neither returns nor stops",
    breaks: "doneStays",
  },
  {
    name: "rejoin-repaired",
    cites: "R24",
    rule: "an attesting task runs again only after each target it failed passed its implementation again",
    breaks: "completionOnFixtures",
  },
  {
    name: "repeat-attestation",
    cites: "R24",
    rule: "Legion tells a target's new head only after the target passed a repeat attestation",
    breaks: "measureDecreases",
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
  },
  {
    name: "early-inputs",
    cites: "R24",
    rule: "a task that started early finishes only when each early input is attested at a head it holds",
    breaks: "attestedMergeOnFixtures",
  },
  {
    name: "no-open-fix",
    cites: "R7a",
    rule: "a task finishes only when no fix of it waits or runs",
    breaks: "doneStays",
  },
  {
    name: "current-ci",
    cites: "R7, R7a",
    rule: "a task finishes only when CI passed at its head",
    breaks: "completionOnFixtures",
  },
  {
    name: "separate-merge",
    cites: "R12",
    rule: "a task that merges by itself goes to its merge, not straight to Done",
    breaks: "mergeOrder",
  },
  {
    name: "merge-needs",
    cites: "R12",
    rule: "a task merges only after each task it needs is Done",
    breaks: "mergeOrder",
  },
  {
    name: "merge-retro",
    cites: "R13",
    rule: "the last step of a task that merges by itself starts the retro with the merger",
    breaks: "oneRetroPerMergeOnFixtures",
  },
  {
    name: "parts-done",
    cites: "R10",
    rule: "a sub-owner reports only after each of its parts is Done",
    breaks: "completionOnFixtures",
  },
  {
    name: "fix-eligible",
    cites: "R7a",
    rule: "a fix starts only for a task whose CI failed after its first implementation step",
    breaks: "onlyAllowedStartsOnFixtures",
  },
  {
    name: "fix-once",
    cites: "R7a",
    rule: "one fix starts for each failing check at each head",
    breaks: "oneFixPerHead",
  },
  {
    name: "fix-drained",
    cites: "R7a",
    rule: "after a fix, its task returns only once no step of the task is active",
    breaks: "onlyAllowedStartsOnFixtures",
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
  },
  {
    name: "v-confirm-stale",
    cites: "F-A, variant",
    rule: "a pass that a later write makes stale runs again at the head that holds the write",
    breaks: "completionOnFixtures",
  },
  {
    name: "v-cleanup-readonly",
    cites: "F-A, variant",
    rule: "a step that runs again with only cleanup commits new to it pushes nothing",
    why: "no property limits a cleanup commit",
  },
  {
    name: "v-substitute",
    cites: "R26, variant",
    rule: "a fresh agent takes an attesting step whose agent wrote behavior of the judged change",
    breaks: "completionOnFixtures",
  },
  {
    name: "v-late-defect",
    cites: "F-C, variant",
    rule: "a later failure of a Done task is a defect of the issue, not a return",
    breaks: "completionOnFixtures",
    unreached:
      "its shortest break takes about 40 steps, more than the ci steps (30): the test must fail both targets after one is Done and the other's fix pushed (faults_test.qnt, lateDefectTest); no random run in 1,000 of its fixture broke it at 30 steps, and 2 in 1,000 at 50",
  },
  {
    name: "v-serialize-joined",
    cites: "F-E, variant",
    rule: "joined steps that share an agent run in turn",
    breaks: "oneStepPerAgent",
  },
  {
    name: "v-notify-head",
    cites: "F-A, variant",
    rule: "Legion tells every newly attested head",
    breaks: "completionOnFixtures",
  },
  {
    name: "v-adopt-head",
    cites: "F-A, variant",
    rule: "a task that started early takes in each newly attested head of its inputs before it finishes",
    breaks: "attestedMergeOnFixtures",
  },
  {
    name: "v-targets-done",
    cites: "the early-start arm, variant",
    rule: "an external attester's task finishes only after its targets are Done",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-cycle",
    cites: "R14",
    rule: "a plan where a task needs itself through other tasks is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-needs-part",
    cites: "R14",
    rule: "a plan where a task needs a part of another task, or a task of another level, is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-steps-and-owner",
    cites: "R14",
    rule: "a plan with a task that has both steps and a sub-owner is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-unattested",
    cites: "R14",
    rule: "a plan with an implementation task that no step attests is refused",
    breaks: "attestedDone",
  },
  {
    name: "refuse-attester-keyed",
    cites: "R14, R26",
    rule: "a plan where every step that attests an implementation task has the key of one of its implementers is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-merge-wait",
    cites: "R14, R12",
    rule: "a plan where a step that attests a task that merges by itself needs a task that waits for that merge is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "refuse-joined-key",
    cites: "R14",
    rule: "a plan with two steps of one key in one group is refused",
    why: "the agent rule still runs the joined steps one at a time",
  },
  {
    name: "refuse-wait-cycle",
    cites: "F-D, variant",
    rule: "a plan with a cycle of waits among starts, reports, finishes and merges is refused",
    breaks: "completionOnFixtures",
  },
  {
    name: "action-subReport",
    cites: "R10",
    rule: "a sub-owner reports its parts' work (the control of the witness didSubReport)",
    breaks: "completionOnFixtures",
  },
];

/** The fault's patch: its first line names the rule and what dropping it breaks. */
export function renderPatch(fault: Fault, drop: string): string {
  const lines = drop.split("\n");
  const at = lines.indexOf(DROP_LINES[0]);
  if (
    at < 1 ||
    lines[at + 1] !== DROP_LINES[1] ||
    at + 2 >= lines.length ||
    lines.lastIndexOf(DROP_LINES[0]) !== at
  ) {
    throw new Error(
      `${DROP_PATH} must hold the lines ${JSON.stringify(DROP_LINES)} once, inside its module`
    );
  }
  const focus = FIXTURE_OF[fault.name] ?? "";
  const outcome = !fault.breaks
    ? `breaks no property, because ${fault.why}`
    : fault.unreached
      ? `breaks ${fault.breaks}, which the ci simulation does not reach: ${fault.unreached}`
      : `breaks ${fault.breaks}`;
  const start = focus ? ` Its runs start from the fixture ${focus}.` : "";
  return [
    `# ${fault.name} (${fault.cites}): ${fault.rule}. Dropping it ${outcome}.${start}`,
    `--- a/${DROP_PATH}`,
    `+++ b/${DROP_PATH}`,
    `@@ -${at},4 +${at},4 @@`,
    ` ${lines[at - 1]}`,
    ...DROP_LINES.map((line) => `-${line}`),
    `+  pure val DROP = "${fault.name}"`,
    `+  pure val FOCUS = "${focus}"`,
    ` ${lines[at + 2]}`,
    "",
  ].join("\n");
}

/** Every patch, by file name. */
export async function renderFaults(): Promise<Map<string, string>> {
  const drop = await readFile(join(MODEL_DIR, "drop.qnt"), "utf8");
  return new Map(FAULTS.map((f) => [`${f.name}.patch`, renderPatch(f, drop)]));
}

export async function writeFaults(outDir: string): Promise<string[]> {
  const files = await renderFaults();
  await mkdir(outDir, { recursive: true });
  await Promise.all([...files].map(([f, text]) => writeFile(join(outDir, f), text)));
  return [...files.keys()];
}

async function main(args: string[]) {
  const [command, ...rest] = args;
  if (command === "write" && rest.length <= 1) {
    const outDir = rest[0] ?? FAULTS_DIR;
    const written = await writeFaults(outDir);
    console.log(`wrote ${written.length} patches to ${outDir}`);
  } else {
    console.error("usage: faults.ts write [<out dir>]");
    process.exit(2);
  }
}

if (import.meta.main) await main(process.argv.slice(2));
