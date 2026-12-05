// The tests' own case list of owner-cases, testdata/owner-cases.json, which they plant and name
// their cases from, so a change of the scenario's list, worlds/owner-cases/cases.json, changes no
// test. packages/pi-legion/.env.test sets SKILL_SCENARIOS_OWNER_CASES_LIST, the variable the case
// list's readers take its path from (run-names.ts OWNER_CASES, owner-cases.sh owner_cases_entry),
// to it in the environment `bun test` starts with, which a test's own process and each process it
// starts with no environment of its own read. A test that starts a process with an environment of
// its own gives it this path.
import path from "node:path";

/** The tests' case list. */
export const OWNER_CASES_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases.json");
