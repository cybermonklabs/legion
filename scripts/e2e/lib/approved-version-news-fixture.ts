import { join } from "node:path";

export const script = join(import.meta.dir, "..", "approved-version-news.sh");

export const driverTest = "TestAnApprovedVersionReachesItsHolderLive";

export const controlFailure = (step: string) =>
  `FAIL ${step}: waited 2m0s for a task queued for the reviewer of AVQ1-1 behind its open turn; last seen: its claim holds no task`;

export const a4 = "a4-the-architect-tells-the-child-reviewer";
export const off = "off-the-architect-tells-the-holders";
export const answers = "answers-a-stale-reviewer-moves-back-a-current-one-comments";

export const plan = (steps: [word: string, step: string, arms: string][], runs: number) =>
  [
    ...steps.map(([word, step, arms]) => `plan step ${word} ${step} ${arms}`),
    `plan runs ${runs}`,
  ].join("\n");
export const fullPlan = plan(
  [
    ["a4", a4, "head"],
    ["off", off, "head base"],
    ["answers", answers, "head"],
  ],
  3
);
export const runLine = (step: string, arm: string, n: number, outcome: string) =>
  `run ${step} ${arm} ${n}: ${outcome} in 140s, 31 model calls`;
export const runsOf = (step: string, arm: string, ...outcomes: string[]) =>
  outcomes.map((outcome, i) => runLine(step, arm, i + 1, outcome));
export const passed = "PASS";
export const failed =
  "FAIL: the reviewer of AS1-2 was sent no Envoy message naming version 2 and the change";
export const retired = [
  {
    step: a4,
    word: "a4",
    headOnly: "(head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203)",
  },
  {
    step: answers,
    word: "answers",
    headOnly:
      "(head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms)",
  },
];
