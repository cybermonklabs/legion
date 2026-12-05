// The tests' own case list of owner-cases, testdata/owner-cases.json, which they plant and name
// their cases from, so a change of the scenario's list, worlds/owner-cases/cases.json, changes no
// test. Importing this module points SKILL_SCENARIOS_OWNER_CASES_LIST, the variable the case
// list's readers take its path from (run-names.ts OWNER_CASES, owner-cases.sh owner_cases_entry), at it.
// run-names.ts reads the list once, as it loads: a test file whose own process reads it imports
// this module first, as a bare import above every other, so it runs before anything that imports
// run-names.ts. A process the test starts takes the variable only when the test gives it: Bun's
// spawn with no `env` passes the environment the test's process started with, not process.env, so
// a test spawns with `env: process.env`, or with OWNER_CASES_FIXTURE in an environment of its own.
import path from "node:path";

/** The tests' case list. */
export const OWNER_CASES_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases.json");
process.env.SKILL_SCENARIOS_OWNER_CASES_LIST = OWNER_CASES_FIXTURE;
