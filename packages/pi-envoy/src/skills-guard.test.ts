import { afterAll, beforeAll, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import * as path from "node:path";
import {
  dispatchFirstSkillFile,
  readDispatchFirstContext,
} from "@legion/envoy-client/dispatch-first";
import {
  brokenSkillLinks,
  bundledAgents,
  misnamedSkills,
  oversizedFiles,
  REPO_ROOT,
  shippedAgents,
  skillLinks,
  stageSkills,
  unresolvedAgentDispatches,
} from "@legion/pi-shared/test/skills-guard";
import { DISPATCH_FIRST_CONTEXT } from "./dispatch-first";

const packageRoot = path.resolve(import.meta.dir, "..");
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
let staged: string;

beforeAll(() => {
  staged = stageSkills("@sjawhar/pi-envoy");
});

afterAll(() => {
  rmSync(path.dirname(staged), { recursive: true, force: true });
});

// If this test fails because it is brittle, delete it.
test("every staged file is under Oh My Pi's spill threshold, so a skill:// read arrives whole", () => {
  expect(oversizedFiles(staged)).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("every skill's frontmatter name is its directory's name", () => {
  expect(misnamedSkills(staged)).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("the injected dispatch-first context is the repository's skill, which fits its budget on every host", () => {
  const file = dispatchFirstSkillFile(path.join(REPO_ROOT, "skills"));
  const skill = readFileSync(file, "utf8");
  expect(skill.split("\n").length).toBeLessThan(60);
  expect(DISPATCH_FIRST_CONTEXT).toBe(readDispatchFirstContext(file));
  expect(DISPATCH_FIRST_CONTEXT.length).toBeLessThan(6_000);
});

// If this test fails because it is brittle, delete it.
test("every skill://<name>/<path> link names a file of this partition, and its #anchor a heading in it", () => {
  expect(brokenSkillLinks(skillLinks([staged]), staged)).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test.skipIf(omp === undefined && !onActions)(
  "every task agent the staged skills dispatch is one this plugin ships or Oh My Pi bundles",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const available = new Set([...shippedAgents(packageRoot), ...(await bundledAgents(omp))]);
    expect(unresolvedAgentDispatches([staged], available)).toEqual([]);
  }
);
