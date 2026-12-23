import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import * as path from "node:path";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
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

test("every skill:// name a shipped skill or a daemon prompt uses is a skill some role can load", () => {
  const every = everyRowSkills();
  const community = COMMUNITY_PACKAGES.flatMap((name) => [...every[name]]);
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
