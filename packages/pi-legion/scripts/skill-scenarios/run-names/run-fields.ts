import { FAMILIES } from "../run-name-parts";
import { SCORED_SCENARIOS } from "../scored-scenarios";

export const BATCH_SCENARIOS = [
  "ask-on-message",
  "measure-before-ask",
  "brainstorm",
  "spec-writing",
  "spec-rewrite",
] as const;
export type BatchScenario = (typeof BATCH_SCENARIOS)[number];
export function isBatchScenario(scenario: string): scenario is BatchScenario {
  return (BATCH_SCENARIOS as readonly string[]).includes(scenario);
}

const RUN_CASES: Readonly<Record<string, readonly string[]>> = {
  "controller-p0": FAMILIES,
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
