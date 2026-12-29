import { readFileSync } from "node:fs";
import path from "node:path";
import {
  FAMILIES,
  type FORWARD_SCENARIOS,
  OWNER_CASES_ARMS,
  OWNER_CASES_SETS,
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
export const OWNER_CASES_TEXT = readFileSync(OWNER_CASES_LIST, "utf8");

const isOwnerCasesSet = (set: unknown): set is (typeof OWNER_CASES_SETS)[number] =>
  (OWNER_CASES_SETS as readonly unknown[]).includes(set);

export function ownerCaseNames(list: string, text: string): string[] {
  const cases: unknown = JSON.parse(text);
  if (!Array.isArray(cases) || cases.length === 0)
    throw new Error(`${list} is no list of owner cases with one case at least`);
  const names = cases.map((kase: unknown, at) => {
    const fields = typeof kase === "object" && kase !== null ? kase : {};
    const name = "case" in fields ? fields.case : undefined;
    const issue = "issue" in fields ? fields.issue : undefined;
    const set = "set" in fields ? fields.set : undefined;
    if (typeof name !== "string" || !/^[a-z][a-z0-9]*$/.test(name))
      throw new Error(`${list}: owner case ${at} has no name of lowercase letters and digits`);
    if (typeof issue !== "string" || !isOwnerCasesSet(set))
      throw new Error(
        `${list}: owner case ${at} names no issue, or no set of ${OWNER_CASES_SETS.join(", ")}`
      );
    const named = ownerCaseName(issue, set);
    if (name !== named)
      throw new Error(
        `${list}: owner case ${at} is named ${name}, but the case of ${issue} in ${set} is named ${named}`
      );
    return name;
  });
  const twice = names.find((name, at) => names.indexOf(name) !== at);
  if (twice !== undefined) throw new Error(`${list}: two owner cases are named ${twice}`);
  return names;
}
export const OWNER_CASE_NAMES: readonly string[] = ownerCaseNames(
  OWNER_CASES_LIST,
  OWNER_CASES_TEXT
);
const OWNER_CASES_CASES = OWNER_CASE_NAMES.flatMap((name) =>
  OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${name}-${arm}-${family}`))
);

export const FORWARD_WORLDS: Readonly<
  Record<(typeof FORWARD_SCENARIOS)[number], readonly string[]>
> = {
  "forward-only": [
    "retro-defect",
    "merge-defect",
    "merge-refused",
    "retro-thread",
    "merge-stacked",
    "word-test-broken",
    "word-test-new",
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
  ...FORWARD_WORLDS,
};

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
  const cases = RUN_CASES[scenario];
  if (cases === undefined) return { scenario, case: "", label: rest, n };
  const runCase = longestFirst(cases).find(
    (known) => rest.startsWith(`${known}-`) && rest.length > known.length + 1
  );
  return runCase === undefined
    ? { scenario, case: undefined, label: rest, n }
    : { scenario, case: runCase, label: rest.slice(runCase.length + 1), n };
}
