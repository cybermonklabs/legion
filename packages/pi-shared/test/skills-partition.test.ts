import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import * as path from "node:path";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT, stageSkills } from "./skills-guard";

// scripts/pi-plugin-prepack.sh says which of the repository's skills each plugin ships: a pi-envoy
// skill joins its list there, and a Legion skill joins a row of src/role-skills.json.
// The two lists must partition skills/
// exactly: a directory in neither list ships with no plugin, so a prompt that loads it fails the
// daemon's boot gate; one in both ships twice, and Oh My Pi would discover two skills of one name.
// The lists are read the way the pack reads them, by staging each partition, rather than by
// parsing the script.
//
// `stageSkills` leaves the removal of each staging to its caller, and both stagings below would
// run at module scope, where a throw from either would skip a removal registered after it. The
// suite's own TMPDIR holds them instead: the fixture reserves it here, and points `TMPDIR` at it
// in a `beforeAll` whose `afterAll` removes it. Both stagings run in a hook below that one, so a
// `bun test -t <pattern>` that selects no row of this file stages nothing: it runs no hook, and a
// staging at module scope would land in the caller's own TMPDIR and stay there.
temporaryTmpdir("staged-skills-partition");

const skillsRoot = path.join(REPO_ROOT, "skills");
const skillDirectories = readdirSync(skillsRoot)
  .filter((entry) => statSync(path.join(skillsRoot, entry)).isDirectory())
  .sort();
/** Where each plugin's partition is staged, and the skill directories found there. */
let envoy = "";
let legion = "";
const envoySkills: string[] = [];
const legionSkills: string[] = [];

beforeAll(() => {
  envoy = stageSkills("@sjawhar/pi-envoy");
  legion = stageSkills("@sjawhar/pi-legion");
  envoySkills.push(...readdirSync(envoy).sort());
  legionSkills.push(...readdirSync(legion).sort());
});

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

test("no skill is in both partitions", () => {
  expect(envoySkills.filter((skill) => legionSkills.includes(skill))).toEqual([]);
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

// Every `skill://<name>` a shipped skill or a daemon prompt names, bare or with a path, must be a
// skill some session can load: one of the two plugins' partitions of this repository's skills/, or
// one a role's row names in a community package pi-legion ships (../src/role-skills.ts). A bare
// name escapes the link guard (skills-guard.ts checks only `skill://<name>/<path>`), so a skill
// could tell its reader to load one nothing ships. Code fences are examples and are skipped.
test("every skill:// name a shipped skill or a daemon prompt uses is a skill some role can load", () => {
  const every = everyRowSkills();
  const community = COMMUNITY_PACKAGES.flatMap((name) => [...every[name]]);
  // Not vacuous: the community packages give the set names of their own.
  expect(community.length).toBeGreaterThan(0);
  const shipped = new Set([...envoySkills, ...legionSkills, ...community]);
  const roots = [envoy, legion, path.join(REPO_ROOT, "packages/daemon/internal/prompts")];
  const missing = roots.flatMap((root) =>
    readdirSync(root, { recursive: true })
      .map(String)
      .filter((file) => file.endsWith(".md"))
      .flatMap((file) => {
        const text = readFileSync(path.join(root, file), "utf8").replace(/```[\s\S]*?```/g, "");
        return [...text.matchAll(/skill:\/\/([a-z0-9](?:[a-z0-9._-]*[a-z0-9])?)/g)]
          .map(([, name]) => name)
          .filter((name) => !shipped.has(name))
          .map((name) => `${file}: skill://${name}`);
      })
  );
  expect(missing).toEqual([]);
});
