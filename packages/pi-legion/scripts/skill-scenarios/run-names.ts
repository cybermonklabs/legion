// run-names.ts: the grammar of a run's name, the one place every reader of a run's name takes it
// from. rig.sh's run_name names each run `<scenario>[-<case>]-<label>-<n>`, and its link in the
// map carries that name (rig.sh's header, "the map"). A scenario, a case and a label may each hold
// a hyphen, so a name is read from the front: the longest scenario it starts with, then, for a
// scenario of RUN_CASES, the longest of its cases, and the rest up to the number is the label. The
// askgate and heads cases come from the catalogs rig.sh reads too: askgate-cases.txt and
// heads-scenarios.txt.
//   bun run-names.ts fields <name>
//     prints runFields(<name>) as JSON, its case null for a name of a scenario of RUN_CASES that
//     names none of its cases and has no own world, or null for a name of no run. rig.sh's run_name
//     refuses each name it would make that this reads as other fields than it meant.
//   bun run-names.ts scenario <name>
//     prints the scored scenario of the run <name> (scoredRunScenario), or exits 1 with the reason
//     for a name of no scored run: rig.sh's run_scenario.
import { readFileSync } from "node:fs";
import path from "node:path";
import { ASKGATE_CASES } from "./askgate-cases";
import { HEADS_SCENARIOS, headsCases } from "./heads-scenarios";
import { OWNER_CASES_ARMS, type OwnerCase, OwnerCases } from "./owner-cases-contracts";
import {
  FAMILIES,
  type FORWARD_SCENARIOS,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
  SEPARATE_POD_KINDS,
} from "./scored-runs-contracts";
import { isScoredScenario, SCORED_SCENARIOS, type ScoredScenario } from "./scored-scenarios";

/** Every scenario score.ts scores from a batch (`rig.sh batch`, rig_scenario's list). */
export const BATCH_SCENARIOS = [
  "ask-on-message",
  "measure-before-ask",
  "tester-proof",
  "brainstorm",
  "askgate",
  "spec-writing",
  "spec-rewrite",
  "reviewer-own-head",
  "reviewer-pass-and-fail",
  "architect-pass-and-fail",
  "fix-judge",
  "tester-reads-no-ci",
] as const;
export type BatchScenario = (typeof BATCH_SCENARIOS)[number];
/** Whether `scenario` is one score.ts scores from a batch. */
export function isBatchScenario(scenario: string): scenario is BatchScenario {
  return (BATCH_SCENARIOS as readonly string[]).includes(scenario);
}

/** The cases of owner-walk, `<kind>-<form>-<family>` (owner-walk.ts parseOwnerWalkCase). */
const OWNER_WALK_CASES = OWNER_WALK_KINDS.flatMap((kind) =>
  OWNER_WALK_FORMS.flatMap((form) => FAMILIES.map((family) => `${kind}-${form}-${family}`))
);
/** The path of owner-cases' case list: the file SKILL_SCENARIOS_OWNER_CASES_LIST names, else
 * `worlds/owner-cases/cases.json`, the scenario's own. owner-cases.sh's owner_cases_entry reads the
 * same variable, which the environment the tests start with sets to their own list
 * (packages/pi-legion/.env.test, owner-cases-fixture.ts). */
const OWNER_CASES_LIST =
  process.env.SKILL_SCENARIOS_OWNER_CASES_LIST ||
  path.join(import.meta.dir, "worlds", "owner-cases", "cases.json");
/** owner-cases' cases, the case list's (OWNER_CASES_LIST, OwnerCases), in the file's order: the 12
 * owners' planning turns, a turn that wrote several plans with every issue of its row in `plans`,
 * then the five cases of B2. Each B2 case keeps `plans` of its one issue: the B2 item `earlier` is
 * about that issue's plan. They are read here because a run's name carries one; owner-cases.ts
 * takes them from here, as this module imports none that imports it. */
export const OWNER_CASES: readonly OwnerCase[] = OwnerCases.parse(
  JSON.parse(readFileSync(OWNER_CASES_LIST, "utf8"))
);
/** The cases of owner-cases, `<case>-<arm>-<family>` (owner-cases.ts parseOwnerCasesCase): every
 * arm of every case, an arm that takes no run of its case's set included, which that parse
 * refuses by name. */
const OWNER_CASES_CASES = OWNER_CASES.flatMap((kase) =>
  OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${kase.case}-${arm}-${family}`))
);

/** The worlds of each forward scenario (scored-job.sh's label_worlds), the case a forward run's
 * name carries: `<scenario>-<world>-<label>-<n>`. */
export const FORWARD_WORLDS: Readonly<
  Record<(typeof FORWARD_SCENARIOS)[number], readonly string[]>
> = {
  "forward-only": [
    "retro-defect",
    "merge-defect",
    "merge-refused",
    "retro-thread",
    "merge-stacked",
    "lane-queue",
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

/** The scenarios whose run's name carries a case before its label, each with its cases: askgate's
 * (askgate-cases.txt), each heads scenario's whose catalog worlds name one (heads-scenarios.txt,
 * with "" for the scenario's own world, whose run names none), the scored scenarios', and each
 * forward scenario's worlds (FORWARD_WORLDS). */
export const RUN_CASES: Readonly<Record<string, readonly string[]>> = {
  askgate: ASKGATE_CASES,
  ...Object.fromEntries(
    HEADS_SCENARIOS.flatMap((scenario) => {
      const cases = headsCases(scenario);
      return cases.some((which) => which !== "") ? [[scenario, cases]] : [];
    })
  ),
  "owner-walk": OWNER_WALK_CASES,
  "owner-cases": OWNER_CASES_CASES,
  "separate-pod": SEPARATE_POD_KINDS,
  "controller-p0": FAMILIES,
  ...FORWARD_WORLDS,
};

/** A run's name read into its fields. */
export interface RunFields {
  readonly scenario: string;
  /** Its case: one of RUN_CASES[scenario], "" for a scenario whose runs carry none and for a heads
   * scenario's own world, and undefined for a name of a scenario of RUN_CASES that names none of
   * its cases and has no own world. */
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
  const runCase = longestFirst(cases.filter((known) => known !== "")).find(
    (known) => rest.startsWith(`${known}-`) && rest.length > known.length + 1
  );
  if (runCase !== undefined)
    return { scenario, case: runCase, label: rest.slice(runCase.length + 1), n };
  return { scenario, case: cases.includes("") ? "" : undefined, label: rest, n };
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
