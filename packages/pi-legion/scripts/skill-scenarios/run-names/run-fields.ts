import { readFileSync } from "node:fs";
import path from "node:path";
import {
  FAMILIES,
  type FORWARD_SCENARIOS,
  ISSUE_KEY_PATTERN,
  isOwnerCasesSet,
  OWNER_CASES_ARMS,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
  ownerCaseName,
  SEPARATE_POD_KINDS,
} from "../run-name-parts";
import { SCORED_SCENARIOS } from "../scored-scenarios";

export const BATCH_SCENARIOS = [
  "ask-on-message",
  "measure-before-ask",
  "tester-proof",
  "brainstorm",
  "spec-writing",
  "spec-rewrite",
] as const;
export type BatchScenario = (typeof BATCH_SCENARIOS)[number];
export function isBatchScenario(scenario: string): scenario is BatchScenario {
  return (BATCH_SCENARIOS as readonly string[]).includes(scenario);
}

const OWNER_WALK_CASES = OWNER_WALK_KINDS.flatMap((kind) =>
  OWNER_WALK_FORMS.flatMap((form) => FAMILIES.map((family) => `${kind}-${form}-${family}`))
);
const OWNER_CASES_LIST =
  process.env.SKILL_SCENARIOS_OWNER_CASES_LIST ||
  path.join(import.meta.dir, "..", "worlds", "owner-cases", "cases.json");
export const ownerCasesInput: unknown = JSON.parse(readFileSync(OWNER_CASES_LIST, "utf8"));

function ownerCaseNames(list: string, cases: unknown): string[] {
  if (!Array.isArray(cases) || cases.length === 0)
    throw new Error(`${list} is no nonempty list of owner cases`);
  const entries: unknown[] = cases;
  const names = new Set<string>();
  for (const [at, kase] of entries.entries()) {
    if (
      typeof kase !== "object" ||
      kase === null ||
      !("case" in kase && "issue" in kase && "set" in kase)
    )
      throw new Error(`${list}: owner case ${at} must name its case, issue and set`);
    const { case: name, issue, set } = kase;
    if (
      typeof name !== "string" ||
      typeof issue !== "string" ||
      !ISSUE_KEY_PATTERN.test(issue) ||
      !isOwnerCasesSet(set)
    )
      throw new Error(`${list}: owner case ${at} has an invalid name, issue or set`);
    const expectedName = ownerCaseName(issue, set);
    if (name !== expectedName)
      throw new Error(
        `${list}: owner case ${at}: the case of ${issue} in ${set} is named ${expectedName}`
      );
    if (names.has(name)) throw new Error(`${list}: two owner cases are named ${name}`);
    names.add(name);
  }
  return [...names];
}
const OWNER_CASE_NAMES: readonly string[] = ownerCaseNames(OWNER_CASES_LIST, ownerCasesInput);
const OWNER_CASES_CASES = OWNER_CASE_NAMES.flatMap((name) =>
  OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${name}-${arm}-${family}`))
);

export const FORWARD_WORLDS: Readonly<
  Record<(typeof FORWARD_SCENARIOS)[number], readonly string[]>
> = {
  "forward-only": ["retro-defect", "word-test-new"],
  "forward-owner": [],
};

const FORWARD_RUN_CASES = {
  "forward-only": [
    ...FORWARD_WORLDS["forward-only"],
    "merge-defect",
    "merge-refused",
    "merge-conflict-approved",
    "merge-conflict-unknown",
    "retro-thread",
    "merge-stacked",
    "word-test-broken",
    "retro-closed",
    "retro-merged",
  ],
  "forward-owner": [
    "defect-notice",
    "request-after-signoff",
    "accept-unmet",
    "child-in-retro",
    "child-in-merging",
  ],
};

export const RUN_CASES: Readonly<Record<string, readonly string[]>> = {
  "owner-walk": OWNER_WALK_CASES,
  "owner-cases": OWNER_CASES_CASES,
  "separate-pod": SEPARATE_POD_KINDS,
  "controller-p0": FAMILIES,
  ...FORWARD_RUN_CASES,
};

export const ROLE_REPLAY_ARMS = [
  "old",
  "new",
  ...["shared", "architect", "controller", "workers"].flatMap((group) => [
    `ctl-${group}`,
    `loss-${group}`,
  ]),
] as const;

export interface RunFields {
  readonly scenario: string;
  readonly case: string | undefined;
  readonly label: string;
  readonly n: number;
}

const longestFirst = (names: readonly string[]) => names.toSorted((a, b) => b.length - a.length);
const SCENARIOS_LONGEST_FIRST = longestFirst([...BATCH_SCENARIOS, ...SCORED_SCENARIOS]);

export function runFields(name: string): RunFields | undefined {
  const numbered = /^(.+)-(\d+)$/.exec(name);
  if (numbered === null) return undefined;
  const [, stem = "", number = ""] = numbered;
  const n = Number(number);
  const scenario = SCENARIOS_LONGEST_FIRST.find((known) => stem.startsWith(`${known}-`));
  if (scenario === undefined) return undefined;
  const rest = stem.slice(scenario.length + 1);
  if (scenario === "role-replay") {
    const [, id = ""] = /^([ACIMPTVX][0-9]{2})-/.exec(rest) ?? [];
    const arm = ROLE_REPLAY_ARMS.find((candidate) => rest.startsWith(`${id}-${candidate}-`));
    if (!id || !arm) return { scenario, case: undefined, label: rest, n };
    const replayCase = `${id}-${arm}`;
    const label = rest.slice(replayCase.length + 1);
    return { scenario, case: label ? replayCase : undefined, label, n };
  }
  const cases = RUN_CASES[scenario];
  if (cases === undefined) return { scenario, case: "", label: rest, n };
  const runCase = longestFirst(cases).find(
    (known) => rest.startsWith(`${known}-`) && rest.length > known.length + 1
  );
  return runCase === undefined
    ? { scenario, case: undefined, label: rest, n }
    : { scenario, case: runCase, label: rest.slice(runCase.length + 1), n };
}
