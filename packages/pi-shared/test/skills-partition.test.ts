import { beforeAll, expect, test } from "bun:test";
import { readdirSync, statSync } from "node:fs";
import * as path from "node:path";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { REPO_ROOT, stageSkills } from "./skills-guard";

temporaryTmpdir("staged-skills-partition");

const skillsRoot = path.join(REPO_ROOT, "skills");
const skillDirectories = readdirSync(skillsRoot)
  .filter((entry) => statSync(path.join(skillsRoot, entry)).isDirectory())
  .sort();
let envoy = "";
let legion = "";
const envoySkills: string[] = [];
const legionSkills: string[] = [];

beforeAll(() => {
  envoy = stageSkills("@sjawhar/pi-envoy");
  legion = stageSkills("@sjawhar/pi-legion");
  envoySkills.push(...readdirSync(envoy).sort());
  legionSkills.push(...readdirSync(legion).sort());
}, 210_000);

test("shared Oh My Pi sessions receive sdd with its worker brief script and task template", () => {
  expect(envoySkills).toContain("using-dispatch");
  expect(legionSkills).toContain("sdd");
  const skill = path.join(legion, "sdd");
  for (const file of ["SKILL.md", "scripts/brief-parts.sh", "assets/task-block.md"]) {
    expect(statSync(path.join(skill, file)).isFile()).toBe(true);
  }
});

test("the two partitions together are every skill directory", () => {
  expect([...envoySkills, ...legionSkills].sort()).toEqual(skillDirectories);
});

test("a staged skill is a copy of the repository's", () => {
  for (const [staged, skills] of [
    [envoy, envoySkills],
    [legion, legionSkills],
  ] as const) {
    for (const skill of skills) {
      expect(readdirSync(path.join(staged, skill), { recursive: true }).sort()).toEqual(
        readdirSync(path.join(skillsRoot, skill), { recursive: true }).sort()
      );
    }
  }
});

test("a package this repository does not ship has no partition", () => {
  expect(() => stageSkills("@sjawhar/pi-shared")).toThrow("unknown plugin package");
});
