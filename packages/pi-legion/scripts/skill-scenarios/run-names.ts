import { readFileSync } from "node:fs";
import path from "node:path";
import { OWNER_CASES_ARMS, type OwnerCase, OwnerCases } from "./owner-cases-contracts";
import {
  FAMILIES,
  type FORWARD_SCENARIOS,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
} from "./scored-runs-contracts";
import {
  isScoredScenario,
  ROLE_REPLAY_GROUPS,
  roleReplayControlArms,
  SCORED_SCENARIOS,
  type ScoredScenario,
} from "./scored-scenarios";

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
  path.join(import.meta.dir, "worlds", "owner-cases", "cases.json");
export const OWNER_CASES: readonly OwnerCase[] = OwnerCases.parse(
  JSON.parse(readFileSync(OWNER_CASES_LIST, "utf8"))
);
const OWNER_CASES_CASES = OWNER_CASES.flatMap((kase) =>
  OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${kase.case}-${arm}-${family}`))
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
  "controller-p0": FAMILIES,
  ...FORWARD_WORLDS,
};

export const ROLE_REPLAY_ARMS = [
  "old",
  "new",
  ...ROLE_REPLAY_GROUPS.flatMap(roleReplayControlArms),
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

export function scoredRunScenario(name: string): ScoredScenario {
  const fields = runFields(name);
  if (fields === undefined || !isScoredScenario(fields.scenario) || !fields.case)
    throw new Error(
      `${name} is no scored run's name: a scored run is <scenario>-<case>-<label>-<n>, its scenario one of ${SCORED_SCENARIOS.join(", ")} and its case one of that scenario's`
    );
  return fields.scenario;
}

const USAGE = "usage: run-names.ts fields <name> | scenario <name>";

if (import.meta.main) {
  const [command, name, ...rest] = Bun.argv.slice(2);
  if (command === "fields" && name !== undefined && rest.length === 0) {
    const fields = runFields(name);
    console.log(
      JSON.stringify(fields === undefined ? null : { ...fields, case: fields.case ?? null })
    );
  } else if (command === "scenario" && name !== undefined && rest.length === 0) {
    try {
      console.log(scoredRunScenario(name));
    } catch (error) {
      console.error(`run-names.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(1);
    }
  } else {
    console.error(USAGE);
    process.exit(2);
  }
}
