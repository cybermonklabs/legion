interface ScoredFacts {
  readonly caseVariable: string;
  readonly caseReader: string;
  readonly run: string;
  readonly cell: string | null;
  readonly quota: "scored" | "eligible";
  readonly group: "form" | "arm" | null;
  readonly arms: boolean;
  readonly gateway429: boolean;
  readonly labelFeatures: boolean;
  readonly panels: boolean;
  readonly replay: boolean;
  readonly timedCalls: boolean;
  readonly labelSkill: string | null;
}
export const SCORED = {
  "owner-walk": {
    caseVariable: "SKILL_SCENARIOS_OWNER_WALK_CASE",
    caseReader: "owner_walk_case",
    run: "run_owner_walk",
    cell: "owner_walk_cell",
    quota: "scored",
    group: "form",
    arms: false,
    gateway429: false,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: false,
    labelSkill: null,
  },
  "owner-cases": {
    caseVariable: "SKILL_SCENARIOS_OWNER_CASES_CASE",
    caseReader: "owner_cases_case",
    run: "run_owner_cases",
    cell: "owner_cases_cell",
    quota: "scored",
    group: "arm",
    arms: true,
    gateway429: true,
    labelFeatures: true,
    panels: true,
    replay: true,
    timedCalls: false,
    labelSkill: null,
  },
  "controller-p0": {
    caseVariable: "SKILL_SCENARIOS_FAMILY",
    caseReader: "controller_p0_case",
    run: "run_controller_p0",
    cell: "controller_p0_cell",
    quota: "eligible",
    group: null,
    arms: false,
    gateway429: false,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: true,
    labelSkill: "legion-controller",
  },
  "forward-only": {
    caseVariable: "SKILL_SCENARIOS_FORWARD_WORLD",
    caseReader: "forward_world_name",
    run: "run_forward",
    cell: null,
    quota: "scored",
    group: null,
    arms: false,
    gateway429: false,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: false,
    labelSkill: null,
  },
  "forward-owner": {
    caseVariable: "SKILL_SCENARIOS_FORWARD_WORLD",
    caseReader: "forward_world_name",
    run: "run_forward",
    cell: null,
    quota: "scored",
    group: null,
    arms: false,
    gateway429: false,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: false,
    labelSkill: null,
  },
  "role-replay": {
    caseVariable: "SKILL_SCENARIOS_ROLE_REPLAY_CASE",
    caseReader: "role_replay_case",
    run: "run_role_replay",
    cell: "role_replay_cell",
    quota: "scored",
    group: "arm",
    arms: true,
    gateway429: true,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: false,
    labelSkill: null,
  },
} as const satisfies Record<string, ScoredFacts>;

export const ROLE_REPLAY_GROUPS = ["shared", "architect", "controller", "workers"] as const;
export type RoleReplayGroup = (typeof ROLE_REPLAY_GROUPS)[number];

export function isRoleReplayGroup(value: unknown): value is RoleReplayGroup {
  return ROLE_REPLAY_GROUPS.some((group) => group === value);
}

export function roleReplayControlArms(group: RoleReplayGroup) {
  return [`ctl-${group}`, `loss-${group}`] as const;
}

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
export function scoredFacts(scenario: string): ScoredFacts | undefined {
  return isScoredScenario(scenario) ? SCORED[scenario] : undefined;
}

const FACTS = [
  "caseVariable",
  "caseReader",
  "run",
  "cell",
  "quota",
  "arms",
  "gateway429",
  "labelFeatures",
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
      const words = facts.map((fact) => {
        const value = row[fact];
        return value === null ? "-" : value === true ? "yes" : value === false ? "no" : value;
      });
      console.log(words.join(" "));
    } catch (error) {
      console.error(
        `scored-scenarios.ts: ${error instanceof Error ? error.message : String(error)}`
      );
      process.exit(1);
    }
  }
}
