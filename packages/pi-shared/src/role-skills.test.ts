import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  COMMUNITY_PACKAGES,
  everyRowSkills,
  parseRoleSkills,
  ROLE_SKILL_ROWS,
  roleSkills,
  SKILL_SOURCES,
} from "./role-skills";

/** The table as committed, read as a file rather than through the module, so a row the module
 *  dropped while parsing is still seen here. */
const committed: Record<string, unknown> = JSON.parse(
  readFileSync(path.join(import.meta.dir, "role-skills.json"), "utf8")
);

test("the table has one row for each Legion role and the controller, and nothing else", () => {
  const rows = Object.keys(committed).filter((key) => key !== "//");
  expect(rows.sort()).toEqual([...ROLE_SKILL_ROWS].sort());
});

test("every row names each source, the repository's Legion skills and each community package", () => {
  expect(SKILL_SOURCES).toEqual(["legion", ...COMMUNITY_PACKAGES]);
  for (const row of ROLE_SKILL_ROWS) {
    expect(Object.keys(roleSkills(row)).sort()).toEqual([...SKILL_SOURCES].sort());
  }
});

// R3 of the specification: only the architect sees brainstorming.
test("only the architect's row holds brainstorming", () => {
  const holders = ROLE_SKILL_ROWS.filter((row) =>
    roleSkills(row).superpowers.includes("brainstorming")
  );
  expect(holders).toEqual(["architect"]);
});

// The specification's row "No role": the daemon makes each role's workspace and merges its work,
// no role writes skills or debugs the package, and each role prompt stands in for the start text.
test("no row holds a skill that no role sees", () => {
  const noRole = [
    "using-superpowers",
    "using-git-worktrees",
    "finishing-a-development-branch",
    "writing-skills",
    "diagnosing-superpowers",
  ];
  for (const row of ROLE_SKILL_ROWS) {
    expect(roleSkills(row).superpowers.filter((skill) => noRole.includes(skill))).toEqual([]);
  }
});

test("each row lists a source's skills once each, sorted", () => {
  for (const row of ROLE_SKILL_ROWS) {
    for (const source of SKILL_SOURCES) {
      const skills = roleSkills(row)[source];
      expect([...new Set(skills)].sort()).toEqual([...skills]);
    }
  }
});

test("every row's skills together are each skill some row names, by source", () => {
  const every = everyRowSkills();
  for (const source of SKILL_SOURCES) {
    const named = [...new Set(ROLE_SKILL_ROWS.flatMap((row) => roleSkills(row)[source]))].sort();
    expect([...every[source]]).toEqual(named);
  }
  // Not vacuous: the table names skills of each source.
  for (const source of SKILL_SOURCES) expect(every[source].length).toBeGreaterThan(0);
});

test("a table the module cannot read is refused, naming what is wrong", () => {
  const row = { legion: [], superpowers: [], "compound-engineering": [] };
  const table = Object.fromEntries(ROLE_SKILL_ROWS.map((name) => [name, row]));
  expect(() => parseRoleSkills(table)).not.toThrow();
  expect(() => parseRoleSkills({ ...table, retro: row })).toThrow('row "retro" is not a role');
  const { tester: _dropped, ...withoutTester } = table;
  expect(() => parseRoleSkills(withoutTester)).toThrow('has no row "tester"');
  expect(() => parseRoleSkills({ ...table, tester: { ...row, gstack: ["x"] } })).toThrow(
    'row "tester" names the source "gstack"'
  );
  expect(() => parseRoleSkills({ ...table, tester: { legion: [], superpowers: [] } })).toThrow(
    'row "tester" has no "compound-engineering" list'
  );
  expect(() => parseRoleSkills({ ...table, tester: { ...row, superpowers: ["b", "a"] } })).toThrow(
    'row "tester" lists its superpowers skills out of order or twice'
  );
  expect(() => parseRoleSkills({ ...table, tester: { ...row, superpowers: ["../x"] } })).toThrow(
    'row "tester" names the superpowers skill "../x"'
  );
});
