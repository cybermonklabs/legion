// scored-scenarios.ts: the table of the scored scenarios (SCORED), each with its facts, the one
// place a branch of the rig, the Job, the scorer or the contracts on a scored scenario reads them
// from, so a scenario added here takes no other's facts in silence. It imports nothing, so every
// module reads it, the contracts too.
//   bun scored-scenarios.ts
//     prints each scored scenario, one a line: rig.sh's cmd_run, cmd_batch, cmd_score and
//     check-stored read it.
//   bun scored-scenarios.ts <scenario> <fact>...
//     prints the facts of the scenario's row that the shell reads, in the order named, on one line:
//     each name of FACTS, a boolean as `yes` or `no` and a null as `-`. It exits 1, naming the
//     scored scenarios, for a scenario that is none, and 2 for a fact it has none of. rig.sh's
//     scored_scenario and scored-job.sh read it.

/** What the rig, the Job, the scorer and the contracts read of a scored scenario (SCORED). */
interface ScoredFacts {
  /** The variable that names a run's case to `rig.sh run`. */
  readonly caseVariable: string;
  /** The tool beside this module whose `cases` command prints each case with the scored runs it
   * takes, `<case> <count>` a line, or null for forward scenarios, whose Job takes staged bundles. */
  readonly casesTool: string | null;
  /** The rig.sh function (owner-cases.sh's among them, which rig.sh sources) that prints the case
   * caseVariable names, and fails, naming its cases, when it names none of them or when a run of
   * it lacks what it takes from outside the rig (`rig.sh run`, `rig.sh batch-scored`). */
  readonly caseReader: string;
  /** The rig.sh function (owner-cases.sh's among them) that runs one run of it in the run's
   * directory, given the run's name, the case caseReader printed and its label (`rig.sh run`);
   * run_forward also takes the scenario after the name. */
  readonly run: string;
  /** The rig.sh function that prints one case's cell (`rig.sh cell`), or null for forward
   * scenarios, whose cells are read with `rig.sh forward-cell`. */
  readonly cell: string | null;
  /** How the rig counts the runs of a cell that fill its count, which `rig.sh batch-scored`
   * launches until it reaches and `rig.sh check-stored` finds no case beyond (rig.sh scored_count,
   * cmd_check_stored): `scored`, each run whose row.json outcome is scored; `eligible`, the runs
   * `score.ts quota` counts, the scored runs less the control label's runs held to their bound
   * (scored-runs.ts controllerQuota). rig.sh refuses a row that names another (scored_scenario). */
  readonly quota: "scored" | "eligible";
  /** What a case's second field names, a group of cases a cell can be keyed by and a label group
   * of its Job runs: owner-walk's form, owner-cases' arm; null for a scenario whose case is one
   * field, which each label of its Job runs. */
  readonly group: "form" | "arm" | null;
  /** Whether its cells are each arm's, over the cases its Job ran, with a line for each arm
   * (`score.ts arms`); else each case's cell is its own. */
  readonly arms: boolean;
  /** Whether the rig error row of a run of it names a gateway 429 its transcript ended a turn on
   * (rig.sh name_gateway_429), and the lines of its cells count the launches that did
   * (gateway_429_count). */
  readonly gateway429: boolean;
  /** Whether `rig.sh batch-scored` reads each label's feature record once its texts are built
   * (label-features.ts, rig.sh read_label_features), which a run of it takes (owner-cases.sh
   * run_owner_cases). */
  readonly labelFeatures: boolean;
  /** Whether two blind panels judge its judged clauses, so a clause of its run can be split, and
   * its cells count their split runs (scored-runs-contracts.ts ScoredRow, CellLine). */
  readonly panels: boolean;
  /** Whether its runs replay a case rebuilt by rebuild.ts: each row carries the replay's records
   * and each cell counts the runs that wrote no plan or one Legion's daemon refuses whole
   * (scored-runs-contracts.ts ScoredRow, CellLine), and a run is held to neither the rule of its
   * own Dispatch nor the gh stand-in's gap, the case's checkout among the places it reads its
   * skills (score.ts unscored, ownPlaces). */
  readonly replay: boolean;
  /** Whether score.ts times each tool call of its runs by the result that answers it (runCalls). */
  readonly timedCalls: boolean;
  /** A skill its labels compare beside the Dispatch and worker skills, whose read outside the
   * run's own places is a rig error (score.ts unscored), or null for none. */
  readonly labelSkill: string | null;
  /** The prefix of its steps in scored-job.sh, `<job>_groups` and the rest (its "Each scored
   * scenario's steps"), or null for forward scenarios, which run `forward_job`. */
  readonly job: string | null;
}
/** The scored scenarios (`rig.sh batch-scored`), each with its facts: score.ts scores each run of
 * one alone (`score.ts runs <runs dir> --run <name>`), through its scorer of score.ts's
 * SCORED_SCORERS, or through scoreForwardRun for the forward scenarios. */
export const SCORED = {
  "owner-walk": {
    caseVariable: "SKILL_SCENARIOS_OWNER_WALK_CASE",
    casesTool: "owner-walk.ts",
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
    job: "owner_walk",
  },
  "owner-cases": {
    caseVariable: "SKILL_SCENARIOS_OWNER_CASES_CASE",
    casesTool: "owner-cases.ts",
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
    job: "owner_cases",
  },
  "separate-pod": {
    caseVariable: "SKILL_SCENARIOS_SEPARATE_POD_KIND",
    casesTool: "separate-pod.ts",
    caseReader: "separate_pod_case",
    run: "run_separate_pod",
    cell: "separate_pod_cell",
    quota: "scored",
    group: null,
    arms: false,
    gateway429: false,
    labelFeatures: false,
    panels: false,
    replay: false,
    timedCalls: false,
    labelSkill: null,
    job: "separate_pod",
  },
  "controller-p0": {
    caseVariable: "SKILL_SCENARIOS_FAMILY",
    casesTool: "controller-p0.ts",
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
    job: "controller_p0",
  },
  "forward-only": {
    caseVariable: "SKILL_SCENARIOS_FORWARD_WORLD",
    casesTool: null,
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
    job: null,
  },
  "forward-owner": {
    caseVariable: "SKILL_SCENARIOS_FORWARD_WORLD",
    casesTool: null,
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
    job: null,
  },
} as const satisfies Record<string, ScoredFacts>;
export type ScoredScenario = keyof typeof SCORED;
/** The scored scenarios, in SCORED's order. */
export const SCORED_SCENARIOS: readonly string[] = Object.keys(SCORED);
/** Whether `scenario` is a scored scenario. */
export function isScoredScenario(scenario: string): scenario is ScoredScenario {
  return SCORED_SCENARIOS.includes(scenario);
}
/** The scored scenario `scenario` names, or a refusal that names the scored scenarios. */
export function scoredScenario(scenario: string): ScoredScenario {
  if (!isScoredScenario(scenario))
    throw new Error(
      `${scenario} is no scored scenario; the scored scenarios are ${SCORED_SCENARIOS.join(", ")}`
    );
  return scenario;
}
/** The facts of `scenario`'s row, or undefined for a scenario that is no scored one (a batch
 * scenario's row of score.ts, say), which has none of them. */
export function scoredFacts(scenario: string): ScoredFacts | undefined {
  return isScoredScenario(scenario) ? SCORED[scenario] : undefined;
}

/** The facts the shell reads, each by its name on the command line. */
const FACTS = [
  "caseVariable",
  "casesTool",
  "caseReader",
  "run",
  "cell",
  "quota",
  "group",
  "arms",
  "gateway429",
  "labelFeatures",
  "job",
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
