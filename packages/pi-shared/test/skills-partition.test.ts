import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import * as path from "node:path";
import { temporaryTmpdir } from "@legion/test-fixtures/temporary-tmpdir";
import { REPO_ROOT, stageSkills } from "./skills-guard";

temporaryTmpdir("staged-skills-partition");

const skillsRoot = path.join(REPO_ROOT, "skills");
const skillDirectories = readdirSync(skillsRoot)
  .filter((entry) => statSync(path.join(skillsRoot, entry)).isDirectory())
  .sort();
let envoy = "";
let dispatch = "";
let legion = "";
const envoySkills: string[] = [];
const dispatchSkills: string[] = [];
const legionSkills: string[] = [];

function frontMatterPlugins(skill: string): string[] {
  const text = readFileSync(path.join(skillsRoot, skill, "SKILL.md"), "utf8");
  const frontMatter = /^---\r?\n([\s\S]*?)\r?\n---\r?\n/.exec(text)?.[1] ?? "";
  const parsed = Bun.YAML.parse(frontMatter) as { metadata?: { plugins?: unknown } } | null;
  const plugins = parsed?.metadata?.plugins;
  return typeof plugins === "string" ? plugins.split(" ") : [];
}

beforeAll(() => {
  envoy = stageSkills("@sjawhar/pi-envoy");
  dispatch = stageSkills("@sjawhar/pi-dispatch");
  legion = stageSkills("@sjawhar/pi-legion");
  envoySkills.push(...readdirSync(envoy).sort());
  dispatchSkills.push(...readdirSync(dispatch).sort());
  legionSkills.push(...readdirSync(legion).sort());
}, 210_000);

test("the packages ship their own skills, not the personal sdd skill", () => {
  expect(envoySkills).toContain("envoy");
  expect(dispatchSkills).toContain("using-dispatch");
  expect(legionSkills).toContain("legion-fast-feedback");
  expect([...envoySkills, ...dispatchSkills, ...legionSkills]).not.toContain("sdd");
});

test("no skill ships in two of the three plugins, so a session that loads them lists each once", () => {
  const all = [...envoySkills, ...dispatchSkills, ...legionSkills];
  expect(all.filter((skill, index) => all.indexOf(skill) !== index)).toEqual([]);
});

test("the three plugins' skills together are every skill directory", () => {
  expect([...new Set([...envoySkills, ...dispatchSkills, ...legionSkills])].sort()).toEqual(
    skillDirectories
  );
});

test("each skill pi-dispatch ships is one whose front matter names pi-dispatch", () => {
  expect(
    dispatchSkills.filter((skill) => !frontMatterPlugins(skill).includes("pi-dispatch"))
  ).toEqual([]);
});

test("a staged skill is a copy of the repository's", () => {
  for (const [staged, skills] of [
    [envoy, envoySkills],
    [dispatch, dispatchSkills],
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
