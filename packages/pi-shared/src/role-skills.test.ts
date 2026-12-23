import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { allowModelInvocation, parseRoleSkills, ROLE_SKILL_ROWS, roleSkills } from "./role-skills";

// R3 of the specification: only the architect sees brainstorming.
test("only the architect's row holds brainstorming", () => {
  const holders = ROLE_SKILL_ROWS.filter((row) =>
    roleSkills(row).superpowers.includes("brainstorming")
  );
  expect(holders).toEqual(["architect"]);
});

test("only the architect role names a resolvable goal-check skill", () => {
  const skill = "legion-goal-check";
  const holders = ROLE_SKILL_ROWS.filter((row) => roleSkills(row).legion.includes(skill));
  expect(holders).toEqual(["architect"]);
  const file = path.resolve(import.meta.dir, "../../../skills", skill, "SKILL.md");
  const metadata = /^---\n([\s\S]*?)\n---\n/.exec(readFileSync(file, "utf8"));
  expect(Bun.YAML.parse(metadata?.[1] ?? "")).toHaveProperty("name", skill);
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

test("a skill the model may invoke loses the one disable-model-invocation line of its frontmatter and keeps every other byte, and a file whose frontmatter holds no such line is refused", () => {
  const body = "\n# x\n\ndisable-model-invocation: true\n";
  expect(
    allowModelInvocation(
      "x/SKILL.md",
      `---\nname: x\ndisable-model-invocation: true\nargument-hint: "[y]"\n---\n${body}`
    )
  ).toBe(`---\nname: x\nargument-hint: "[y]"\n---\n${body}`);
  // The line last in the frontmatter, just before its closing fence.
  expect(
    allowModelInvocation("x/SKILL.md", `---\nname: x\ndisable-model-invocation: true\n---\n${body}`)
  ).toBe(`---\nname: x\n---\n${body}`);
  for (const text of [
    // The line in the body alone, outside the frontmatter.
    `---\nname: x\n---\n${body}`,
    "---\nname: x\ndisable-model-invocation: false\n---\n",
    // No frontmatter at all.
    "name: x\ndisable-model-invocation: true\n",
  ]) {
    expect(() => allowModelInvocation("x/SKILL.md", text), text).toThrow("x/SKILL.md");
  }
});
