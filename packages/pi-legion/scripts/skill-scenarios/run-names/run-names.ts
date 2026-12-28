import { readFileSync } from "node:fs";
import { type OwnerCase, OwnerCases } from "../owner-cases-contracts";
import { isScoredScenario, SCORED_SCENARIOS, type ScoredScenario } from "../scored-scenarios";
import { OWNER_CASES_LIST, runFields } from "./run-fields";

export {
  BATCH_SCENARIOS,
  type BatchScenario,
  FORWARD_WORLDS,
  isBatchScenario,
  RUN_CASES,
  type RunFields,
  runFields,
} from "./run-fields";

export const OWNER_CASES: readonly OwnerCase[] = OwnerCases.parse(
  JSON.parse(readFileSync(OWNER_CASES_LIST, "utf8"))
);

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
