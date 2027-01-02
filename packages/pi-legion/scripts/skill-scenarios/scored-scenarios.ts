interface ScoredFacts {
  readonly caseVariable: string;
  readonly caseReader: string;
  readonly run: string;
  readonly cell: string;
  readonly labelSkill: string;
}
export const SCORED = {
  "controller-p0": {
    caseVariable: "SKILL_SCENARIOS_FAMILY",
    caseReader: "controller_p0_case",
    run: "run_controller_p0",
    cell: "controller_p0_cell",
    labelSkill: "legion-controller",
  },
} as const satisfies Record<string, ScoredFacts>;
export type ScoredScenario = keyof typeof SCORED;
export const SCORED_SCENARIOS: readonly string[] = Object.keys(SCORED);
export function isScoredScenario(scenario: string): scenario is ScoredScenario {
  return SCORED_SCENARIOS.includes(scenario);
}
export function scoredScenario(scenario: string): ScoredScenario {
  if (!isScoredScenario(scenario))
    throw new Error(
      `${scenario} is no scored scenario; the scored scenarios are ${SCORED_SCENARIOS.join(", ")}`
    );
  return scenario;
}
const FACTS = [
  "caseVariable",
  "caseReader",
  "run",
  "cell",
] as const satisfies readonly (keyof ScoredFacts)[];
type ShellFact = (typeof FACTS)[number];
const isShellFact = (name: string): name is ShellFact =>
  (FACTS as readonly string[]).includes(name);

if (import.meta.main) {
  const [scenario, ...facts] = Bun.argv.slice(2);
  if (scenario === undefined) {
    for (const each of SCORED_SCENARIOS) console.log(each);
  } else if (facts.length === 0 || !facts.every(isShellFact)) {
    console.error(
      `usage: scored-scenarios.ts [<scenario> <fact>...], each fact one of ${FACTS.join(", ")}`
    );
    process.exit(2);
  } else {
    try {
      const row: ScoredFacts = SCORED[scoredScenario(scenario)];
      console.log(facts.map((fact) => row[fact]).join(" "));
    } catch (error) {
      console.error(
        `scored-scenarios.ts: ${error instanceof Error ? error.message : String(error)}`
      );
      process.exit(1);
    }
  }
}
