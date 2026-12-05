// run-names.ts: the grammar of a run's name, the one place every reader of a run's name takes it
// from, and the table of the scored scenarios (SCORED). rig.sh's run_name names each run
// `<scenario>[-<case>]-<label>-<n>`, and its link in the map carries that name (rig.sh's header,
// "the map"). A scenario, a case and a label may each hold a hyphen, so a name is read from the
// front: the longest scenario it starts with, then, for a scenario of RUN_CASES, the longest of
// its cases, and the rest up to the number is the label.
//   bun run-names.ts fields <name>
//     prints runFields(<name>) as JSON, its case null for a name of a scenario of RUN_CASES that
//     names none of its cases, or null for a name of no run. rig.sh's run_name refuses each name it
//     would make that this reads as other fields than it meant.
//   bun run-names.ts scenario <name>
//     prints the scored scenario of the run <name> (scoredRunScenario), or exits 1 with the reason
//     for a name of no scored run: rig.sh's run_scenario.
//   bun run-names.ts scored [<scenario>]
//     with no scenario, prints each scored scenario, one a line; with one, its row of SCORED,
//     `<case variable> <cases tool> <cell command> <by arm>`, the last `yes` or `no`,
//     or exits 1, naming the scored scenarios, for a scenario that is none: rig.sh's
//     scored_scenario and scored-job.sh read it.
import { readFileSync } from "node:fs";
import path from "node:path";
import { OWNER_CASES_ARMS, type OwnerCase, OwnerCases } from "./owner-cases-contracts";
import { FAMILIES, OWNER_WALK_FORMS, OWNER_WALK_KINDS } from "./scored-runs-contracts";

/** Every scenario score.ts scores from a batch (`rig.sh batch`, cmd_batch's list). */
export const BATCH_SCENARIOS = [
  "ask-on-message",
  "measure-before-ask",
  "tester-proof",
  "brainstorm",
  "askgate",
  "spec-writing",
  "spec-rewrite",
] as const;
export type BatchScenario = (typeof BATCH_SCENARIOS)[number];
/** Whether `scenario` is one score.ts scores from a batch. */
export function isBatchScenario(scenario: string): scenario is BatchScenario {
  return (BATCH_SCENARIOS as readonly string[]).includes(scenario);
}

/** What the rig and the Job read of a scored scenario (SCORED). */
interface ScoredFacts {
  /** The variable that names a run's case to `rig.sh run`. */
  readonly caseVariable: string;
  /** The tool beside this module whose `cases` command prints each case with the scored runs it
   * takes, `<case> <count>` a line. */
  readonly casesTool: string;
  /** The rig.sh function that prints the line of one case's cell (`rig.sh cell`). */
  readonly cell: string;
  /** Whether a case's second field names a group of cases a cell can be keyed by: owner-walk's
   * form, owner-cases' arm. */
  readonly form: boolean;
  /** Whether its cells are each arm's over the cases its Job ran, with a line for each arm
   * (`score.ts arms`), and its lines count the launches a gateway 429 ended; else each case's cell
   * is its own, at the count its Job ran it to. */
  readonly byArm: boolean;
}
/** The scored scenarios (`rig.sh batch-scored`), each with its facts: score.ts scores each run of
 * one alone (`score.ts runs <runs dir> --run <name>`), through its scorer of score.ts's
 * SCORED_SCORERS, a table keyed as this one is. A branch of the rig, the Job or the scorer on a
 * scored scenario reads its facts here, so a scenario added here takes no other's in silence. */
export const SCORED = {
  "owner-walk": {
    caseVariable: "SKILL_SCENARIOS_OWNER_WALK_CASE",
    casesTool: "owner-walk.ts",
    cell: "owner_walk_cell",
    form: true,
    byArm: false,
  },
  "owner-cases": {
    caseVariable: "SKILL_SCENARIOS_OWNER_CASES_CASE",
    casesTool: "owner-cases.ts",
    cell: "owner_cases_cell",
    form: true,
    byArm: true,
  },
  "controller-p0": {
    caseVariable: "SKILL_SCENARIOS_FAMILY",
    casesTool: "controller-p0.ts",
    cell: "controller_p0_cell",
    form: false,
    byArm: false,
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

/** Every case rig.sh's run_askgate has a prompt for (SKILL_SCENARIOS_ASKGATE_CASE). */
export const ASKGATE_CASES = [
  "facts",
  "link",
  "upload",
  "nochange",
  "nochange-rebuttal",
  "nochange-block",
  "untried",
  "tried",
] as const;
/** The cases of owner-walk, `<kind>-<form>-<family>` (owner-walk.ts parseOwnerWalkCase). */
const OWNER_WALK_CASES = OWNER_WALK_KINDS.flatMap((kind) =>
  OWNER_WALK_FORMS.flatMap((form) => FAMILIES.map((family) => `${kind}-${form}-${family}`))
);
/** The path of owner-cases' case list: the file SKILL_SCENARIOS_OWNER_CASES_LIST names, else
 * `worlds/owner-cases/cases.json`, the scenario's own. owner-cases.sh's owner_cases_entry reads the same
 * variable, which the tests point at their own list (owner-cases-fixture.ts). */
const OWNER_CASES_LIST =
  process.env.SKILL_SCENARIOS_OWNER_CASES_LIST ||
  path.join(import.meta.dir, "worlds", "owner-cases", "cases.json");
/** owner-cases' cases, the case list's (OWNER_CASES_LIST, OwnerCases), in the file's order: the 12
 * owners' planning turns, a turn that wrote several plans with every issue of its row in `plans`,
 * then the five cases of B2. Each B2 case keeps `plans` of its one issue: the B2 item `earlier` is
 * about that issue's plan. So infra6806 plans INFRA-6806 alone, though its real turn wrote nine
 * plans, and infra7142 plans INFRA-7142. They are read here because a run's name carries one;
 * owner-cases.ts takes them from here, as this module imports none that imports it. */
export const OWNER_CASES: readonly OwnerCase[] = OwnerCases.parse(
  JSON.parse(readFileSync(OWNER_CASES_LIST, "utf8"))
);
/** The cases of owner-cases, `<case>-<arm>-<family>` (owner-cases.ts parseOwnerCasesCase): every
 * arm of every case, an arm that takes no run of its case's set included, which that parse
 * refuses by name. */
const OWNER_CASES_CASES = OWNER_CASES.flatMap((kase) =>
  OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${kase.case}-${arm}-${family}`))
);

/** The scenarios whose run's name carries a case before its label, each with its cases. */
export const RUN_CASES: Readonly<Record<string, readonly string[]>> = {
  askgate: ASKGATE_CASES,
  "owner-walk": OWNER_WALK_CASES,
  "owner-cases": OWNER_CASES_CASES,
  "controller-p0": FAMILIES,
};

/** A run's name read into its fields. */
export interface RunFields {
  readonly scenario: string;
  /** Its case: one of RUN_CASES[scenario], "" for a scenario whose runs carry none, and undefined
   * for a name of a scenario of RUN_CASES that names none of its cases. */
  readonly case: string | undefined;
  readonly label: string;
  readonly n: number;
}

const longestFirst = (names: readonly string[]) => names.toSorted((a, b) => b.length - a.length);
const SCENARIOS_LONGEST_FIRST = longestFirst([...BATCH_SCENARIOS, ...SCORED_SCENARIOS]);

/** The fields of a run's name, `<scenario>[-<case>]-<label>-<n>`, or undefined for a name of no
 * scenario rig.sh runs, or one with no label or no number. A label that starts like a case's tail
 * is read wrong (under case nochange, the label block-x reads as case nochange-block and label x),
 * so rig.sh's run_name refuses to make such a name. */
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

/** The scored scenario a run's name names, `<scenario>-<case>-<label>-<n>` with a case of that
 * scenario, or a refusal that names what a scored run's name is: the one reading of a scored run's
 * scenario, which rig.sh (run_scenario) and score.ts take. */
export function scoredRunScenario(name: string): ScoredScenario {
  const fields = runFields(name);
  if (fields === undefined || !isScoredScenario(fields.scenario) || !fields.case)
    throw new Error(
      `${name} is no scored run's name: a scored run is <scenario>-<case>-<label>-<n>, its scenario one of ${SCORED_SCENARIOS.join(", ")} and its case one of that scenario's`
    );
  return fields.scenario;
}

/** The scenario a run's row is counted under: `<scenario>:<case>` for a run with a case, so the
 * counts are per case and label, and the scenario alone for one with none. */
export function rowScenario(fields: RunFields): string {
  return fields.case ? `${fields.scenario}:${fields.case}` : fields.scenario;
}

const USAGE = "usage: run-names.ts fields <name> | scenario <name> | scored [<scenario>]";

if (import.meta.main) {
  const [command, name, ...rest] = Bun.argv.slice(2);
  if (command === "scored" && name === undefined) {
    for (const scenario of SCORED_SCENARIOS) console.log(scenario);
  } else if (
    (command === "fields" || command === "scenario" || command === "scored") &&
    name !== undefined &&
    rest.length === 0
  ) {
    if (command === "fields") {
      const fields = runFields(name);
      console.log(
        JSON.stringify(fields === undefined ? null : { ...fields, case: fields.case ?? null })
      );
    } else {
      try {
        if (command === "scenario") console.log(scoredRunScenario(name));
        else {
          const { caseVariable, casesTool, cell, byArm } = SCORED[scoredScenario(name)];
          console.log([caseVariable, casesTool, cell, byArm ? "yes" : "no"].join(" "));
        }
      } catch (error) {
        console.error(`run-names.ts: ${error instanceof Error ? error.message : String(error)}`);
        process.exit(1);
      }
    }
  } else {
    console.error(USAGE);
    process.exit(2);
  }
}
