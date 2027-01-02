import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  applyCodexTransform,
  enforcePolicyYaml,
  parseEffectivePolicy,
  stripDisableModelInvocation,
} from "./codex-skill-transform";
import {
  CODEX_EXPLICIT_SKILLS,
  generateRoleFiles,
  type Host,
  hasDisableModelInvocation,
  listGeneratedSkills,
  type RoleSkills,
  readSkillTable,
  SKILL_SOURCE_KEYS,
  type SkillRoots,
  stripModelInvocationLine,
} from "./generate-role-files";

const REPO_ROOT = resolve(import.meta.dir, "..");
const ROLES_DIR = join(REPO_ROOT, ".legion", "roles");
const SKILL_TABLE = readSkillTable(REPO_ROOT);

let work: string;

beforeAll(() => {
  work = mkdtempSync(join(tmpdir(), "role-files-test-"));
});
afterAll(() => {
  rmSync(work, { recursive: true, force: true });
});

function createCommunityFixtures(parent: string, table?: Record<string, RoleSkills>): SkillRoots {
  const useTable = table ?? SKILL_TABLE;
  const roots: Record<string, string> = {};
  for (const source of ["superpowers", "compound-engineering"] as const) {
    const skillsDir = join(parent, "community", source, "skills");
    mkdirSync(skillsDir, { recursive: true });

    const needed = new Set<string>();
    for (const row of Object.values(useTable)) {
      for (const name of row[source]) needed.add(name);
    }

    for (const name of needed) {
      const dir = join(skillsDir, name);
      mkdirSync(dir, { recursive: true });
      const dmi = source === "compound-engineering" && name === "ce-dogfood";
      writeFileSync(
        join(dir, "SKILL.md"),
        `---\nname: ${name}\ndescription: Test fixture for ${name}\n${dmi ? "disable-model-invocation: true\n" : ""}---\n\n# ${name}\n\nFixture content.\n`
      );
    }
    roots[source] = skillsDir;
  }
  return {
    legion: join(REPO_ROOT, "skills"),
    community: roots,
  };
}

// stageTaskAgents does what the image's build does for Claude Code, which has the agents of every role.
function stageTaskAgents(stagedRoot: string, role: string) {
  const staged = join(stagedRoot, role, "claude", "agents");
  mkdirSync(staged, { recursive: true });
  writeFileSync(join(staged, "fresh-reader.md"), "---\nname: fresh-reader\n---\n");
}

describe("per-role equivalence", () => {
  let skillRoots: SkillRoots;
  let outDir: string;

  beforeAll(() => {
    outDir = join(work, "equiv");
    mkdirSync(outDir, { recursive: true });
    skillRoots = createCommunityFixtures(outDir);
  });

  for (const role of Object.keys(SKILL_TABLE)) {
    test(`${role}: generated skills match the role-skills.json table on each host`, () => {
      const row = SKILL_TABLE[role] as Record<string, readonly string[]>;
      const expected = SKILL_SOURCE_KEYS.flatMap((source) => [...row[source]]).sort();

      for (const host of ["omp", "claude", "codex"] as const) {
        const result = generateRoleFiles({
          role,
          host,
          outDir: join(outDir, `${role}-${host}`),
          repoRoot: REPO_ROOT,
          skillRoots,
        });

        expect(result.skills.sort()).toEqual(expected);

        const listed = listGeneratedSkills(join(outDir, `${role}-${host}`), host, role);
        expect(listed).toEqual(expected);

        for (const name of expected) {
          const file = join(outDir, `${role}-${host}`, host, "skills", role, name, "SKILL.md");
          expect(existsSync(file)).toBe(true);
        }
      }
    });
  }
});

describe("role text delivery", () => {
  let skillRoots: SkillRoots;

  beforeAll(() => {
    skillRoots = createCommunityFixtures(join(work, "roletext-fixtures"));
  });

  for (const role of Object.keys(SKILL_TABLE)) {
    test(`${role}: role text is delivered when .legion/roles/${role}.md exists`, () => {
      const outDir = join(work, "roletext", role);
      const result = generateRoleFiles({
        role,
        host: "omp",
        outDir,
        repoRoot: REPO_ROOT,
        skillRoots,
      });

      const roleFile = join(ROLES_DIR, `${role}.md`);
      if (existsSync(roleFile)) {
        expect(result.roleTextPath).not.toBeNull();
        const original = readFileSync(roleFile, "utf8");
        const generated = readFileSync(result.roleTextPath as string, "utf8");
        expect(generated).toBe(original);
      } else {
        expect(result.roleTextPath).toBeNull();
      }
    });
  }
});

describe("host discovery paths", () => {
  let skillRoots: SkillRoots;

  beforeAll(() => {
    skillRoots = createCommunityFixtures(join(work, "discovery-fixtures"));
  });

  test("omp: skills land under <out>/omp/skills/<role>/", () => {
    const outDir = join(work, "discovery-omp");
    const result = generateRoleFiles({
      role: "tester",
      host: "omp",
      outDir,
      repoRoot: REPO_ROOT,
      skillRoots,
    });
    for (const name of result.skills) {
      const path = join(outDir, "omp", "skills", "tester", name, "SKILL.md");
      expect(existsSync(path)).toBe(true);
    }
  });

  test("claude: skills land under <out>/claude/skills/<role>/", () => {
    const outDir = join(work, "discovery-claude");
    const result = generateRoleFiles({
      role: "implementer",
      host: "claude",
      outDir,
      repoRoot: REPO_ROOT,
      skillRoots,
    });
    for (const name of result.skills) {
      const path = join(outDir, "claude", "skills", "implementer", name, "SKILL.md");
      expect(existsSync(path)).toBe(true);
    }
  });

  test("codex: skills land under <out>/codex/skills/<role>/", () => {
    const outDir = join(work, "discovery-codex");
    const result = generateRoleFiles({
      role: "architect",
      host: "codex",
      outDir,
      repoRoot: REPO_ROOT,
      skillRoots,
    });
    for (const name of result.skills) {
      const path = join(outDir, "codex", "skills", "architect", name, "SKILL.md");
      expect(existsSync(path)).toBe(true);
    }
  });

  test("role text lands under <out>/<host>/roles/<role>.md", () => {
    for (const host of ["omp", "claude", "codex"] as const) {
      const outDir = join(work, `discovery-roletext-${host}`);
      const result = generateRoleFiles({
        role: "implementer",
        host,
        outDir,
        repoRoot: REPO_ROOT,
        skillRoots,
      });
      expect(result.roleTextPath).not.toBeNull();
      const path = join(outDir, host, "roles", "implementer.md");
      expect(existsSync(path)).toBe(true);
      expect(readFileSync(path, "utf8")).toBe(
        readFileSync(join(ROLES_DIR, "implementer.md"), "utf8")
      );
    }
  });
});

describe("install script", () => {
  test("install-role-files.sh installs legion skills to a target directory", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const fakeHome = join(work, "install-home");
    mkdirSync(fakeHome, { recursive: true });
    const roleDest = join(work, "install-roles");
    mkdirSync(roleDest, { recursive: true });

    const spDir = join(work, "install-community-sp");
    mkdirSync(join(spDir, "writing-plans"), { recursive: true });
    writeFileSync(
      join(spDir, "writing-plans", "SKILL.md"),
      "---\nname: writing-plans\ndescription: test\n---\n\n# Test\n"
    );
    const ceDir = join(work, "install-community-ce");
    mkdirSync(join(ceDir, "ce-doc-review"), { recursive: true });
    writeFileSync(
      join(ceDir, "ce-doc-review", "SKILL.md"),
      "---\nname: ce-doc-review\ndescription: test\n---\n\n# Test\n"
    );

    const proc = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "planner",
        "--host",
        "omp",
        "--role-dest",
        roleDest,
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
      ],
      {
        env: { ...process.env, HOME: fakeHome },
        stdout: "pipe",
        stderr: "pipe",
      }
    );

    const exitCode = await proc.exited;

    expect(exitCode).toBe(0);

    const ompSkills = join(fakeHome, ".agents", "skills");
    expect(existsSync(join(ompSkills, "legion-fast-feedback", "SKILL.md"))).toBe(true);
    expect(existsSync(join(ompSkills, "legion-plan-review", "SKILL.md"))).toBe(true);
    expect(existsSync(join(ompSkills, "writing-plans", "SKILL.md"))).toBe(true);
    expect(existsSync(join(ompSkills, "ce-doc-review", "SKILL.md"))).toBe(true);
  });

  test("install-role-files.sh refuses missing role", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const proc = Bun.spawn(["bash", script, "--role", "nonexistent", "--host", "omp"], {
      stdout: "pipe",
      stderr: "pipe",
    });
    const exitCode = await proc.exited;
    expect(exitCode).not.toBe(0);
  });

  test("install-role-files.sh target for claude uses CLAUDE_CONFIG_DIR", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const fakeHome = join(work, "install-claude-home");
    const claudeConfig = join(work, "install-claude-config");
    const roleDest = join(work, "install-claude-roles");
    mkdirSync(fakeHome, { recursive: true });
    mkdirSync(claudeConfig, { recursive: true });
    mkdirSync(roleDest, { recursive: true });

    const spDir = join(work, "install-claude-sp");
    mkdirSync(join(spDir, "verification-before-completion"), { recursive: true });
    writeFileSync(
      join(spDir, "verification-before-completion", "SKILL.md"),
      "---\nname: verification-before-completion\ndescription: test\n---\n\n# Test\n"
    );
    const ceDir = join(work, "install-claude-ce");
    mkdirSync(ceDir, { recursive: true });

    const proc = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "merger",
        "--host",
        "claude",
        "--role-dest",
        roleDest,
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
      ],
      {
        env: { ...process.env, HOME: fakeHome, CLAUDE_CONFIG_DIR: claudeConfig },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const exitCode = await proc.exited;
    expect(exitCode).toBe(0);

    expect(
      existsSync(join(claudeConfig, "skills", "verification-before-completion", "SKILL.md"))
    ).toBe(true);
  });

  test("install-role-files.sh target for codex uses HOME/.agents/skills", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const fakeHome = join(work, "install-codex-home");
    mkdirSync(fakeHome, { recursive: true });

    const spDir = join(work, "install-codex-sp");
    mkdirSync(join(spDir, "dispatching-parallel-agents"), { recursive: true });
    writeFileSync(
      join(spDir, "dispatching-parallel-agents", "SKILL.md"),
      "---\nname: dispatching-parallel-agents\ndescription: test\n---\n\n# Test\n"
    );
    const ceDir = join(work, "install-codex-ce");
    mkdirSync(ceDir, { recursive: true });

    const proc = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "controller",
        "--host",
        "codex",
        "--role-dest",
        join(work, "install-codex-roles"),
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
      ],
      {
        env: { ...process.env, HOME: fakeHome },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const exitCode = await proc.exited;
    expect(exitCode).toBe(0);

    expect(
      existsSync(join(fakeHome, ".agents", "skills", "dispatching-parallel-agents", "SKILL.md"))
    ).toBe(true);
  });
});

describe("reviewer control: empty legion skills (main baseline)", () => {
  test("the reviewer's legion row is empty on main", () => {
    const reviewer = SKILL_TABLE.reviewer;
    expect(reviewer).toBeDefined();
    expect(reviewer?.legion).toEqual([]);
  });

  test("reviewer generation succeeds with zero legion skills", () => {
    const outDir = join(work, "reviewer-control");
    const skillRoots = createCommunityFixtures(join(work, "reviewer-fixtures"));
    const result = generateRoleFiles({
      role: "reviewer",
      host: "omp",
      outDir,
      repoRoot: REPO_ROOT,
      skillRoots,
    });
    const reviewer = SKILL_TABLE.reviewer as RoleSkills;
    const legionSkills = result.skills.filter((name) =>
      (reviewer.legion as readonly string[]).includes(name)
    );
    expect(legionSkills).toEqual([]);

    const communityCount = reviewer.superpowers.length + reviewer["compound-engineering"].length;
    expect(result.skills.length).toBe(communityCount);
  });
});

describe("missing skill control", () => {
  test("a legion skill not in skills/ is refused", () => {
    const emptyLegion = join(work, "missing-skill", "empty-skills");
    mkdirSync(emptyLegion, { recursive: true });

    const skillRoots: SkillRoots = {
      legion: emptyLegion,
      community: {},
    };

    expect(() =>
      generateRoleFiles({
        role: "architect",
        host: "omp",
        outDir: join(work, "missing-skill", "out"),
        repoRoot: REPO_ROOT,
        skillRoots,
      })
    ).toThrow(/skill.*not at/i);
  });

  test("a community skill root not provided is refused", () => {
    const skillRoots: SkillRoots = {
      legion: join(REPO_ROOT, "skills"),
      community: {},
    };

    expect(() =>
      generateRoleFiles({
        role: "implementer",
        host: "omp",
        outDir: join(work, "missing-community", "out"),
        repoRoot: REPO_ROOT,
        skillRoots,
      })
    ).toThrow(/no skill root/i);
  });
});

describe("explicit-only skill controls", () => {
  let skillRoots: SkillRoots;

  beforeAll(() => {
    skillRoots = createCommunityFixtures(join(work, "explicit-fixtures"));
  });

  test("thermonuclear source SKILL.md files carry disable-model-invocation: true", () => {
    for (const name of Object.keys(CODEX_EXPLICIT_SKILLS)) {
      const skillFile = join(REPO_ROOT, "skills", name, "SKILL.md");
      expect(existsSync(skillFile)).toBe(true);
      expect(hasDisableModelInvocation(readFileSync(skillFile, "utf8"))).toBe(true);
    }
  });

  test("thermonuclear skills are not in any role's row on main (baseline control)", () => {
    for (const row of Object.values(SKILL_TABLE)) {
      for (const source of SKILL_SOURCE_KEYS) {
        for (const name of row[source]) {
          expect(name).not.toBe("thermonuclear-code-quality");
          expect(name).not.toBe("thermonuclear-deep-review");
        }
      }
    }
  });

  test("ce-dogfood has disable-model-invocation stripped by MODEL_INVOKED", () => {
    const outDir = join(work, "dogfood-test");
    const result = generateRoleFiles({
      role: "tester",
      host: "omp",
      outDir,
      repoRoot: REPO_ROOT,
      skillRoots,
    });
    expect(result.skills).toContain("ce-dogfood");

    const generated = readFileSync(
      join(outDir, "omp", "skills", "tester", "ce-dogfood", "SKILL.md"),
      "utf8"
    );
    expect(hasDisableModelInvocation(generated)).toBe(false);
  });

  test("on codex, explicit-only skills from CODEX_EXPLICIT_SKILLS get an openai.yaml", () => {
    const fixtureDir = join(work, "codex-explicit");
    mkdirSync(join(fixtureDir, "skills", "thermonuclear-code-quality"), { recursive: true });
    writeFileSync(
      join(fixtureDir, "skills", "thermonuclear-code-quality", "SKILL.md"),
      "---\nname: thermonuclear-code-quality\ndescription: test\ndisable-model-invocation: true\n---\n\n# Test\n"
    );

    const minimalTableDir = join(fixtureDir, "packages", "pi-shared", "src");
    mkdirSync(minimalTableDir, { recursive: true });
    writeFileSync(
      join(minimalTableDir, "role-skills.json"),
      JSON.stringify({
        "test-role": {
          legion: ["thermonuclear-code-quality"],
          superpowers: [],
          "compound-engineering": [],
        },
      })
    );
    mkdirSync(join(fixtureDir, ".legion", "roles"), { recursive: true });

    const outDir = join(work, "codex-explicit-out");
    generateRoleFiles({
      role: "test-role",
      host: "codex",
      outDir,
      repoRoot: fixtureDir,
      skillRoots: { legion: join(fixtureDir, "skills"), community: {} },
    });

    const yamlPath = join(
      outDir,
      "codex",
      "skills",
      "test-role",
      "thermonuclear-code-quality",
      "agents",
      "openai.yaml"
    );
    expect(existsSync(yamlPath)).toBe(true);
    const yaml = readFileSync(yamlPath, "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain("Thermonuclear Code Quality");

    const skillText = readFileSync(
      join(outDir, "codex", "skills", "test-role", "thermonuclear-code-quality", "SKILL.md"),
      "utf8"
    );
    expect(hasDisableModelInvocation(skillText)).toBe(false);
  });
});

describe("SkillsPacks overlay 985406c4: reviewer with thermonuclear skills", () => {
  const OVERLAY_TABLE: Record<string, RoleSkills> = {
    ...SKILL_TABLE,
    reviewer: {
      legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
      superpowers: ["requesting-code-review", "verification-before-completion", "writing-skills"],
      "compound-engineering": [],
    },
  };

  test("the overlay reviewer row contains the two thermonuclear skills", () => {
    expect(OVERLAY_TABLE.reviewer.legion).toEqual([
      "thermonuclear-code-quality",
      "thermonuclear-deep-review",
    ]);
  });

  test("reviewer with overlay: generated skills include thermonuclear on each host", () => {
    const overlayRoot = join(work, "overlay-repo");
    const overlayTableDir = join(overlayRoot, "packages", "pi-shared", "src");
    mkdirSync(overlayTableDir, { recursive: true });
    writeFileSync(join(overlayTableDir, "role-skills.json"), JSON.stringify(OVERLAY_TABLE));
    mkdirSync(join(overlayRoot, ".legion", "roles"), { recursive: true });

    const reviewerSrc = join(ROLES_DIR, "reviewer.md");
    if (existsSync(reviewerSrc)) {
      cpSync(reviewerSrc, join(overlayRoot, ".legion", "roles", "reviewer.md"));
    }

    const skillRoots = createCommunityFixtures(join(work, "overlay-fixtures"), OVERLAY_TABLE);

    for (const host of ["omp", "claude", "codex"] as const) {
      const outDir = join(work, `overlay-reviewer-${host}`);
      const result = generateRoleFiles({
        role: "reviewer",
        host,
        outDir,
        repoRoot: overlayRoot,
        skillRoots,
      });

      expect(result.skills).toContain("thermonuclear-code-quality");
      expect(result.skills).toContain("thermonuclear-deep-review");
    }
  });

  test("overlay reviewer on omp: thermonuclear skills keep disable-model-invocation", () => {
    const overlayRoot = join(work, "overlay-omp-repo");
    const overlayTableDir = join(overlayRoot, "packages", "pi-shared", "src");
    mkdirSync(overlayTableDir, { recursive: true });
    writeFileSync(join(overlayTableDir, "role-skills.json"), JSON.stringify(OVERLAY_TABLE));
    mkdirSync(join(overlayRoot, ".legion", "roles"), { recursive: true });

    const skillRoots = createCommunityFixtures(join(work, "overlay-omp-fixtures"), OVERLAY_TABLE);

    const outDir = join(work, "overlay-omp-out");
    generateRoleFiles({
      role: "reviewer",
      host: "omp",
      outDir,
      repoRoot: overlayRoot,
      skillRoots,
    });

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const text = readFileSync(
        join(outDir, "omp", "skills", "reviewer", name, "SKILL.md"),
        "utf8"
      );
      expect(hasDisableModelInvocation(text)).toBe(true);
    }
  });

  test("overlay reviewer on codex: thermonuclear skills get openai.yaml and line stripped", () => {
    const overlayRoot = join(work, "overlay-codex-repo");
    const overlayTableDir = join(overlayRoot, "packages", "pi-shared", "src");
    mkdirSync(overlayTableDir, { recursive: true });
    writeFileSync(join(overlayTableDir, "role-skills.json"), JSON.stringify(OVERLAY_TABLE));
    mkdirSync(join(overlayRoot, ".legion", "roles"), { recursive: true });

    const skillRoots = createCommunityFixtures(join(work, "overlay-codex-fixtures"), OVERLAY_TABLE);

    const outDir = join(work, "overlay-codex-out");
    generateRoleFiles({
      role: "reviewer",
      host: "codex",
      outDir,
      repoRoot: overlayRoot,
      skillRoots,
    });

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const yamlPath = join(outDir, "codex", "skills", "reviewer", name, "agents", "openai.yaml");
      expect(existsSync(yamlPath)).toBe(true);
      const yaml = readFileSync(yamlPath, "utf8");
      expect(yaml).toContain("allow_implicit_invocation: false");

      const text = readFileSync(
        join(outDir, "codex", "skills", "reviewer", name, "SKILL.md"),
        "utf8"
      );
      expect(hasDisableModelInvocation(text)).toBe(false);
    }
  });

  test("overlay reviewer: thermonuclear skills are NOT model-invoked (not stripped on omp/claude)", () => {
    const overlayRoot = join(work, "overlay-noinvoke-repo");
    const overlayTableDir = join(overlayRoot, "packages", "pi-shared", "src");
    mkdirSync(overlayTableDir, { recursive: true });
    writeFileSync(join(overlayTableDir, "role-skills.json"), JSON.stringify(OVERLAY_TABLE));
    mkdirSync(join(overlayRoot, ".legion", "roles"), { recursive: true });

    const skillRoots = createCommunityFixtures(
      join(work, "overlay-noinvoke-fixtures"),
      OVERLAY_TABLE
    );

    for (const host of ["omp", "claude"] as const) {
      const outDir = join(work, `overlay-noinvoke-${host}`);
      generateRoleFiles({
        role: "reviewer",
        host,
        outDir,
        repoRoot: overlayRoot,
        skillRoots,
      });

      for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
        const text = readFileSync(
          join(outDir, host, "skills", "reviewer", name, "SKILL.md"),
          "utf8"
        );
        expect(hasDisableModelInvocation(text)).toBe(true);
      }
    }
  });
});

describe("per-role staging isolation", () => {
  test("staging each role to --target-dir produces isolated directories", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const stageRoot = join(work, "stage-isolation");
    mkdirSync(stageRoot, { recursive: true });

    const spDir = join(work, "stage-sp");
    const ceDir = join(work, "stage-ce");
    for (const name of [
      "brainstorming",
      "dispatching-parallel-agents",
      "executing-plans",
      "receiving-code-review",
      "requesting-code-review",
      "subagent-driven-development",
      "systematic-debugging",
      "test-driven-development",
      "verification-before-completion",
      "writing-plans",
      "writing-skills",
    ]) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }
    for (const name of ["ce-doc-review", "ce-dogfood", "ce-simplify-code", "ce-strategy"]) {
      mkdirSync(join(ceDir, name), { recursive: true });
      const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
      writeFileSync(
        join(ceDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
      );
    }

    const jobs: Promise<void>[] = [];
    for (const role of ["tester", "architect"]) {
      for (const host of ["omp", "codex", "claude"]) {
        const dest = join(stageRoot, role, host, "skills");
        mkdirSync(dest, { recursive: true });
        const proc = Bun.spawn(
          [
            "bash",
            script,
            "--role",
            role,
            "--host",
            host,
            "--target-dir",
            dest,
            "--roles-source",
            "/nonexistent",
            "--community-root",
            `superpowers=${spDir}`,
            "--community-root",
            `compound-engineering=${ceDir}`,
          ],
          { stdout: "pipe", stderr: "pipe" }
        );
        jobs.push(
          proc.exited.then((exitCode) => {
            expect(exitCode).toBe(0);
          })
        );
      }
    }
    await Promise.all(jobs);

    const testerSkills = readdirSync(join(stageRoot, "tester", "omp", "skills")).filter((n) =>
      existsSync(join(stageRoot, "tester", "omp", "skills", n, "SKILL.md"))
    );
    const architectSkills = readdirSync(join(stageRoot, "architect", "omp", "skills")).filter((n) =>
      existsSync(join(stageRoot, "architect", "omp", "skills", n, "SKILL.md"))
    );

    expect(testerSkills.length).toBe(5);
    expect(architectSkills.length).toBe(19);

    expect(testerSkills).not.toContain("brainstorming");
    expect(testerSkills).not.toContain("writing-plans");

    expect(architectSkills).toContain("legion-fast-feedback");
    expect(architectSkills).toContain("brainstorming");
  });

  describe("every role and host staged with 985406c4 overlay", () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const hosts: Host[] = ["omp", "claude", "codex"];
    const overlayTable: Record<string, RoleSkills> = {
      ...SKILL_TABLE,
      reviewer: {
        legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
        superpowers: ["requesting-code-review", "verification-before-completion", "writing-skills"],
        "compound-engineering": [],
      },
    };
    let table: string;
    let spDir: string;
    let ceDir: string;

    beforeAll(() => {
      const tableDir = join(work, "overlay-stage-table");
      table = join(tableDir, "role-skills.json");
      spDir = join(work, "overlay-stage-sp");
      ceDir = join(work, "overlay-stage-ce");
      mkdirSync(tableDir, { recursive: true });
      writeFileSync(table, JSON.stringify(overlayTable));

      const rows = Object.values(overlayTable);
      for (const name of new Set(rows.flatMap((row) => row.superpowers))) {
        mkdirSync(join(spDir, name), { recursive: true });
        writeFileSync(
          join(spDir, name, "SKILL.md"),
          `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
        );
      }
      for (const name of new Set(rows.flatMap((row) => row["compound-engineering"]))) {
        mkdirSync(join(ceDir, name), { recursive: true });
        const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
        writeFileSync(
          join(ceDir, name, "SKILL.md"),
          `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
        );
      }
    });

    for (const [role, row] of Object.entries(overlayTable)) {
      test(role, async () => {
        const staged = hosts.map((host) => ({
          dest: join(work, "overlay-stage-root", role, host, "skills"),
          host,
        }));
        await Promise.all(
          staged.map(async ({ dest, host }) => {
            mkdirSync(dest, { recursive: true });
            const proc = Bun.spawn(
              [
                "bash",
                script,
                "--role",
                role,
                "--host",
                host,
                "--target-dir",
                dest,
                "--skill-table",
                table,
                "--roles-source",
                "/nonexistent",
                "--community-root",
                `superpowers=${spDir}`,
                "--community-root",
                `compound-engineering=${ceDir}`,
              ],
              { stdout: "pipe", stderr: "pipe" }
            );
            expect(await proc.exited).toBe(0);
          })
        );

        const expected = [...row.legion, ...row.superpowers, ...row["compound-engineering"]].sort();
        for (const { dest, host } of staged) {
          const installed = readdirSync(dest).filter((n) => existsSync(join(dest, n, "SKILL.md")));
          expect(installed.sort(), host).toEqual(expected);
        }
      });
    }
  });

  test("reviewer-only: thermonuclear skills staged with explicit-only controls", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");

    const overlayTable: Record<string, RoleSkills> = {
      reviewer: {
        legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
        superpowers: ["requesting-code-review", "verification-before-completion", "writing-skills"],
        "compound-engineering": [],
      },
    };
    const tableDir = join(work, "reviewer-only-table");
    mkdirSync(tableDir, { recursive: true });
    writeFileSync(join(tableDir, "role-skills.json"), JSON.stringify(overlayTable));

    const spDir = join(work, "reviewer-only-sp");
    for (const name of [
      "requesting-code-review",
      "verification-before-completion",
      "writing-skills",
    ]) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }

    mkdirSync(join(work, "reviewer-only-ce"), { recursive: true });
    const hosts = ["omp", "claude", "codex"] as const;
    const jobs: Promise<void>[] = [];
    for (const host of hosts) {
      const dest = join(work, "reviewer-only-out", host, "skills");
      mkdirSync(dest, { recursive: true });
      const proc = Bun.spawn(
        [
          "bash",
          script,
          "--role",
          "reviewer",
          "--host",
          host,
          "--target-dir",
          dest,
          "--skill-table",
          join(tableDir, "role-skills.json"),
          "--roles-source",
          "/nonexistent",
          "--community-root",
          `superpowers=${spDir}`,
          "--community-root",
          `compound-engineering=${join(work, "reviewer-only-ce")}`,
        ],
        { stdout: "pipe", stderr: "pipe" }
      );
      jobs.push(
        proc.exited.then((exitCode) => {
          expect(exitCode).toBe(0);
        })
      );
    }
    await Promise.all(jobs);

    for (const host of hosts) {
      const dest = join(work, "reviewer-only-out", host, "skills");
      const installed = readdirSync(dest).filter((n) => existsSync(join(dest, n, "SKILL.md")));
      expect(installed.length).toBe(5);

      expect(installed).toContain("thermonuclear-code-quality");
      expect(installed).toContain("thermonuclear-deep-review");

      if (host !== "codex") {
        for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
          const text = readFileSync(join(dest, name, "SKILL.md"), "utf8");
          expect(hasDisableModelInvocation(text)).toBe(true);
          expect(existsSync(join(dest, name, "agents", "openai.yaml"))).toBe(false);
        }
      }
      if (host === "codex") {
        for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
          const text = readFileSync(join(dest, name, "SKILL.md"), "utf8");
          expect(hasDisableModelInvocation(text)).toBe(false);
          const yamlPath = join(dest, name, "agents", "openai.yaml");
          expect(existsSync(yamlPath)).toBe(true);
          const yaml = readFileSync(yamlPath, "utf8");
          expect(yaml).toContain("allow_implicit_invocation: false");
        }
      }
    }
  });

  test("missing community root is a failure", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const dest = join(work, "missing-community-out");
    mkdirSync(dest, { recursive: true });

    const proc = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "implementer",
        "--host",
        "omp",
        "--target-dir",
        dest,
        "--roles-source",
        "/nonexistent",
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exitCode = await proc.exited;
    const stderr = await new Response(proc.stderr).text();

    expect(exitCode).not.toBe(0);
    expect(stderr).toContain("no community root for superpowers");
  });

  test("Dockerfile staging command simulation: per-role isolation verified", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const stageRoot = join(work, "dockerfile-sim");
    mkdirSync(stageRoot, { recursive: true });

    const spDir = join(work, "dockerfile-sim-sp");
    const ceDir = join(work, "dockerfile-sim-ce");
    const allSp = new Set<string>();
    const allCe = new Set<string>();
    for (const row of Object.values(SKILL_TABLE)) {
      for (const n of row.superpowers) allSp.add(n);
      for (const n of row["compound-engineering"]) allCe.add(n);
    }
    for (const name of allSp) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }
    for (const name of allCe) {
      mkdirSync(join(ceDir, name), { recursive: true });
      const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
      writeFileSync(
        join(ceDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
      );
    }

    const roles = Object.keys(SKILL_TABLE);
    const hosts: Host[] = ["omp", "claude", "codex"];
    const jobs: Promise<void>[] = [];
    for (const role of roles) {
      for (const host of hosts) {
        const dest = join(stageRoot, role, host, "skills");
        const proc = Bun.spawn(
          [
            "bash",
            script,
            "--role",
            role,
            "--host",
            host,
            "--target-dir",
            dest,
            "--roles-source",
            "/nonexistent",
            "--community-root",
            `superpowers=${spDir}`,
            "--community-root",
            `compound-engineering=${ceDir}`,
          ],
          { stdout: "pipe", stderr: "pipe" }
        );
        jobs.push(
          proc.exited.then((exitCode) => {
            expect(exitCode).toBe(0);
          })
        );
      }
    }
    await Promise.all(jobs);

    for (const role of roles) {
      const row = SKILL_TABLE[role];
      const expected = [...row.legion, ...row.superpowers, ...row["compound-engineering"]].sort();
      for (const host of hosts) {
        const dest = join(stageRoot, role, host, "skills");
        const installed = readdirSync(dest)
          .filter((n) => existsSync(join(dest, n, "SKILL.md")))
          .sort();
        expect(installed).toEqual(expected);
      }
    }

    const testerOmp = join(stageRoot, "tester", "omp", "skills");
    expect(existsSync(join(testerOmp, "brainstorming"))).toBe(false);
    expect(existsSync(join(testerOmp, "writing-plans"))).toBe(false);
    expect(existsSync(join(testerOmp, "ce-strategy"))).toBe(false);
  });
});

describe("real deployed role data", () => {
  test("every legion skill in the table exists in skills/ with a SKILL.md", () => {
    const legionSkills = new Set<string>();
    for (const row of Object.values(SKILL_TABLE)) {
      for (const name of row.legion) legionSkills.add(name);
    }
    for (const name of legionSkills) {
      const dir = join(REPO_ROOT, "skills", name);
      expect(existsSync(dir)).toBe(true);
      expect(existsSync(join(dir, "SKILL.md"))).toBe(true);
    }
  });

  test("every role text file referenced in role-skills.json exists in .legion/roles/", () => {
    for (const role of Object.keys(SKILL_TABLE)) {
      const roleFile = join(ROLES_DIR, `${role}.md`);
      if (role === "controller") {
        expect(existsSync(roleFile)).toBe(false);
      } else {
        expect(existsSync(roleFile)).toBe(true);
        const text = readFileSync(roleFile, "utf8");
        expect(text.length).toBeGreaterThan(0);
      }
    }
  });

  test("generated skills from real sources have SKILL.md with valid frontmatter", () => {
    const outDir = join(work, "real-data-frontmatter");
    const skillRoots: SkillRoots = {
      legion: join(REPO_ROOT, "skills"),
      community: {},
    };

    for (const role of Object.keys(SKILL_TABLE)) {
      const row = SKILL_TABLE[role];
      if (row.legion.length === 0) continue;

      const fixtureRoot = join(work, "real-data-fixture", role);
      const fixtureTableDir = join(fixtureRoot, "packages", "pi-shared", "src");
      mkdirSync(fixtureTableDir, { recursive: true });
      writeFileSync(
        join(fixtureTableDir, "role-skills.json"),
        JSON.stringify({
          [role]: { legion: row.legion, superpowers: [], "compound-engineering": [] },
        })
      );
      mkdirSync(join(fixtureRoot, ".legion", "roles"), { recursive: true });
      const roleFile = join(ROLES_DIR, `${role}.md`);
      if (existsSync(roleFile)) {
        cpSync(roleFile, join(fixtureRoot, ".legion", "roles", `${role}.md`));
      }

      for (const host of ["omp", "claude", "codex"] as const) {
        const hostOut = join(outDir, `${role}-${host}`);
        const result = generateRoleFiles({
          role,
          host,
          outDir: hostOut,
          repoRoot: fixtureRoot,
          skillRoots,
        });

        for (const name of result.skills) {
          const skillMd = join(hostOut, host, "skills", role, name, "SKILL.md");
          const text = readFileSync(skillMd, "utf8");
          expect(text.startsWith("---\n")).toBe(true);
          expect(text).toContain(`name: ${name}`);
        }
      }
    }
  });

  test("generated file modes: SKILL.md is readable by all, not world-writable", () => {
    const outDir = join(work, "real-data-modes");
    const fixtureRoot = join(work, "real-data-modes-fixture");
    const fixtureTableDir = join(fixtureRoot, "packages", "pi-shared", "src");
    const testerRow = SKILL_TABLE.tester as RoleSkills;
    mkdirSync(fixtureTableDir, { recursive: true });
    writeFileSync(
      join(fixtureTableDir, "role-skills.json"),
      JSON.stringify({
        tester: { legion: testerRow.legion, superpowers: [], "compound-engineering": [] },
      })
    );
    mkdirSync(join(fixtureRoot, ".legion", "roles"), { recursive: true });
    cpSync(join(ROLES_DIR, "tester.md"), join(fixtureRoot, ".legion", "roles", "tester.md"));

    const skillRoots: SkillRoots = { legion: join(REPO_ROOT, "skills"), community: {} };
    generateRoleFiles({
      role: "tester",
      host: "omp",
      outDir,
      repoRoot: fixtureRoot,
      skillRoots,
    });

    for (const name of testerRow.legion) {
      const skillMd = join(outDir, "omp", "skills", "tester", name, "SKILL.md");
      const stat = statSync(skillMd);
      expect(stat.mode & 0o400).toBe(0o400);
      expect(stat.mode & 0o002).toBe(0);
    }

    const roleText = join(outDir, "omp", "roles", "tester.md");
    const roleStat = statSync(roleText);
    expect(roleStat.mode & 0o400).toBe(0o400);
    expect(roleStat.mode & 0o002).toBe(0);
  });

  test("install script on real data: omp installs to HOME/.agents/skills (not .omp/agent/skills)", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const fakeHome = join(work, "real-omp-home");
    const roleDest = join(work, "real-omp-roles");
    mkdirSync(fakeHome, { recursive: true });
    mkdirSync(roleDest, { recursive: true });

    const proc = Bun.spawn(
      ["bash", script, "--role", "tester", "--host", "omp", "--role-dest", roleDest],
      {
        env: { ...process.env, HOME: fakeHome },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const _exitCode = await proc.exited;
    const _stderr = await new Response(proc.stderr).text();

    const tableDir = join(work, "real-omp-table");
    mkdirSync(tableDir, { recursive: true });
    writeFileSync(
      join(tableDir, "role-skills.json"),
      JSON.stringify({
        tester: { legion: ["legion-fast-feedback"], superpowers: [], "compound-engineering": [] },
      })
    );

    const proc2 = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "tester",
        "--host",
        "omp",
        "--role-dest",
        roleDest,
        "--skill-table",
        join(tableDir, "role-skills.json"),
      ],
      {
        env: { ...process.env, HOME: fakeHome },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const exitCode2 = await proc2.exited;

    expect(exitCode2).toBe(0);

    expect(
      existsSync(join(fakeHome, ".agents", "skills", "legion-fast-feedback", "SKILL.md"))
    ).toBe(true);
    expect(existsSync(join(fakeHome, ".omp", "agent", "skills"))).toBe(false);

    const installed = readFileSync(
      join(fakeHome, ".agents", "skills", "legion-fast-feedback", "SKILL.md"),
      "utf8"
    );
    const source = readFileSync(
      join(REPO_ROOT, "skills", "legion-fast-feedback", "SKILL.md"),
      "utf8"
    );
    expect(installed).toBe(source);

    expect(existsSync(join(roleDest, "tester.md"))).toBe(true);
    const roleInstalled = readFileSync(join(roleDest, "tester.md"), "utf8");
    const roleSource = readFileSync(join(ROLES_DIR, "tester.md"), "utf8");
    expect(roleInstalled).toBe(roleSource);
  });

  test("install script does not affect the current worker plugin path", async () => {
    const script = join(REPO_ROOT, "scripts", "install-role-files.sh");
    const fakeHome = join(work, "no-sideeffect-home");
    const roleDest = join(work, "no-sideeffect-roles");
    mkdirSync(fakeHome, { recursive: true });
    mkdirSync(roleDest, { recursive: true });

    const tableDir = join(work, "no-sideeffect-table");
    mkdirSync(tableDir, { recursive: true });
    writeFileSync(
      join(tableDir, "role-skills.json"),
      JSON.stringify({
        tester: { legion: ["legion-fast-feedback"], superpowers: [], "compound-engineering": [] },
      })
    );

    const proc = Bun.spawn(
      [
        "bash",
        script,
        "--role",
        "tester",
        "--host",
        "omp",
        "--role-dest",
        roleDest,
        "--skill-table",
        join(tableDir, "role-skills.json"),
      ],
      {
        env: { ...process.env, HOME: fakeHome },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const exitCode = await proc.exited;
    expect(exitCode).toBe(0);

    const agentsDir = join(fakeHome, ".agents", "skills");
    expect(existsSync(agentsDir)).toBe(true);

    expect(existsSync(join(fakeHome, ".omp"))).toBe(false);
    expect(existsSync(join(fakeHome, ".claude"))).toBe(false);
  });
});

describe("stripModelInvocationLine", () => {
  test("strips the line when present", () => {
    const input = "---\nname: test\ndisable-model-invocation: true\n---\n\n# Test\n";
    const output = stripModelInvocationLine("test.md", input, true);
    expect(output).toBe("---\nname: test\n---\n\n# Test\n");
  });

  test("throws when required and absent", () => {
    const input = "---\nname: test\n---\n\n# Test\n";
    expect(() => stripModelInvocationLine("test.md", input, true)).toThrow(/front matter has no/);
  });

  test("returns unchanged when not required and absent", () => {
    const input = "---\nname: test\n---\n\n# Test\n";
    expect(stripModelInvocationLine("test.md", input, false)).toBe(input);
  });
});

describe("hasDisableModelInvocation", () => {
  test("true for skill with the line", () => {
    expect(
      hasDisableModelInvocation("---\nname: x\ndisable-model-invocation: true\n---\n\nBody\n")
    ).toBe(true);
  });

  test("false without the line", () => {
    expect(hasDisableModelInvocation("---\nname: x\n---\n\nBody\n")).toBe(false);
  });

  test("false without frontmatter", () => {
    expect(hasDisableModelInvocation("# No frontmatter\n")).toBe(false);
  });
});

describe("launch-time activation", () => {
  const ACTIVATE_SCRIPT = join(REPO_ROOT, "scripts", "activate-role.sh");
  const INSTALL_SCRIPT = join(REPO_ROOT, "scripts", "install-role-files.sh");

  const REVIEWER_OVERLAY: Record<string, RoleSkills> = {
    ...SKILL_TABLE,
    reviewer: {
      legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
      superpowers: ["requesting-code-review", "verification-before-completion", "writing-skills"],
      "compound-engineering": [],
    },
  };
  let sharedStagedRoot: string;

  let proxyInstallScript: string;

  beforeAll(async () => {
    const proxyDir = join(work, "proxy-scripts");
    mkdirSync(proxyDir, { recursive: true });
    cpSync(INSTALL_SCRIPT, join(proxyDir, "install-role-files.sh"));
    const buildResult = await Bun.build({
      entrypoints: [join(REPO_ROOT, "scripts", "codex-skill-transform.ts")],
      target: "bun",
      outdir: proxyDir,
      naming: "codex-skill-transform.js",
    });
    if (!buildResult.success) {
      throw new Error(`prebuild codex-skill-transform.js failed: ${buildResult.logs.join("\n")}`);
    }
    proxyInstallScript = join(proxyDir, "install-role-files.sh");
  });

  for (const [role, row] of Object.entries(REVIEWER_OVERLAY)) {
    beforeAll(async () => {
      const staged = await stageRoleForEachHost(join(work, "act-shared"), role, row);
      sharedStagedRoot = staged.stagedRoot;
    });
  }

  async function stageRoleForEachHost(
    base: string,
    role: string,
    row: RoleSkills
  ): Promise<{ stagedRoot: string }> {
    const stagedRoot = join(base, "staged");
    const spDir = join(base, "sp");
    const ceDir = join(base, "ce");

    for (const name of row.superpowers) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }
    for (const name of row["compound-engineering"]) {
      mkdirSync(join(ceDir, name), { recursive: true });
      const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
      writeFileSync(
        join(ceDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
      );
    }

    const tableFile = join(base, "role-skills.json");
    writeFileSync(tableFile, JSON.stringify({ [role]: row }));

    await Promise.all(
      ["omp", "claude", "codex"].map(async (host) => {
        const dest = join(stagedRoot, role, host, "skills");
        mkdirSync(dest, { recursive: true });
        const args = [
          "bash",
          proxyInstallScript,
          "--role",
          role,
          "--host",
          host,
          "--target-dir",
          dest,
          "--skill-table",
          tableFile,
          "--skills-source",
          join(REPO_ROOT, "skills"),
          "--roles-source",
          "/nonexistent",
          "--community-root",
          `superpowers=${spDir}`,
          "--community-root",
          `compound-engineering=${ceDir}`,
        ];
        const proc = Bun.spawn(args, { stdout: "pipe", stderr: "pipe" });
        const exitCode = await proc.exited;
        if (exitCode !== 0) {
          const stderr = await new Response(proc.stderr).text();
          throw new Error(`staging failed for ${role}/${host} (exit ${exitCode}): ${stderr}`);
        }
      })
    );
    stageTaskAgents(stagedRoot, role);
    return { stagedRoot };
  }

  async function stageOneRole(
    base: string,
    role: string,
    host: string,
    table?: Record<string, RoleSkills>,
    dogfood = "---\nname: ce-dogfood\ndescription: test\ndisable-model-invocation: true\n---\n\n# ce-dogfood\n"
  ): Promise<{ stagedRoot: string }> {
    const useTable = table ?? SKILL_TABLE;
    const stagedRoot = join(base, "staged");
    const spDir = join(base, "sp");
    const ceDir = join(base, "ce");
    const row = useTable[role];
    if (!row) throw new Error(`no entry for role ${role}`);
    for (const n of row.superpowers) {
      mkdirSync(join(spDir, n), { recursive: true });
      writeFileSync(
        join(spDir, n, "SKILL.md"),
        `---\nname: ${n}\ndescription: test\n---\n\n# ${n}\n`
      );
    }
    for (const n of row["compound-engineering"]) {
      mkdirSync(join(ceDir, n), { recursive: true });
      writeFileSync(
        join(ceDir, n, "SKILL.md"),
        n === "ce-dogfood" ? dogfood : `---\nname: ${n}\ndescription: test\n---\n\n# ${n}\n`
      );
    }
    const tableFile = join(base, "role-skills.json");
    writeFileSync(tableFile, JSON.stringify(useTable));
    const dest = join(stagedRoot, role, host, "skills");
    mkdirSync(dest, { recursive: true });
    const proc = Bun.spawn(
      [
        "bash",
        INSTALL_SCRIPT,
        "--role",
        role,
        "--host",
        host,
        "--target-dir",
        dest,
        "--skill-table",
        tableFile,
        "--roles-source",
        "/nonexistent",
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exitCode = await proc.exited;
    if (exitCode !== 0) {
      const stderr = await new Response(proc.stderr).text();
      throw new Error(`stageOneRole failed for ${role}/${host}: ${stderr}`);
    }
    if (host === "claude") stageTaskAgents(stagedRoot, role);
    return { stagedRoot };
  }

  function activate(args: string[]) {
    return Bun.spawn(["bash", ACTIVATE_SCRIPT, ...args], { stdout: "pipe", stderr: "pipe" });
  }

  test("activating a role creates symlinks to staged skills", async () => {
    const base = join(work, "act-basic");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;

    const target = join(base, "discovery");
    const proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    const stdout = await new Response(proc.stdout).text();
    expect(stdout).toContain("activated role=implementer host=omp");

    const entries = readdirSync(target);
    const row = SKILL_TABLE.implementer;
    const expected = [...row.legion, ...row.superpowers, ...row["compound-engineering"]];
    expect(entries.sort()).toEqual(expected.sort());

    for (const name of entries) {
      const full = join(target, name);
      expect(lstatSync(full).isSymbolicLink()).toBe(true);
      expect(readlinkSync(full)).toBe(join(stagedRoot, "implementer", "omp", "skills", name));
      expect(existsSync(join(full, "SKILL.md"))).toBe(true);
    }
  });

  test("every role x host with 985406c4 overlay", async () => {
    const overlayTable = REVIEWER_OVERLAY;
    const base = join(work, "act-all-overlay");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;

    const jobs: Promise<void>[] = [];
    for (const role of Object.keys(overlayTable)) {
      for (const host of ["omp", "claude", "codex"] as const) {
        const target = join(base, "d", role, host);
        const proc = activate([
          "--role",
          role,
          "--host",
          host,
          "--staged-root",
          stagedRoot,
          "--target",
          target,
        ]);
        jobs.push(
          proc.exited.then((exitCode) => {
            expect(exitCode).toBe(0);
          })
        );
      }
    }
    await Promise.all(jobs);

    for (const role of Object.keys(overlayTable)) {
      for (const host of ["omp", "claude", "codex"] as const) {
        const target = join(base, "d", role, host);
        const row = overlayTable[role];
        const expected = [...row.legion, ...row.superpowers, ...row["compound-engineering"]].sort();
        const linked = readdirSync(target)
          .filter((n) => lstatSync(join(target, n)).isSymbolicLink())
          .sort();
        expect(linked).toEqual(expected);
      }
    }
  });

  test("reviewer -> implementer switch removes reviewer links completely", async () => {
    const overlayTable = REVIEWER_OVERLAY;
    const base = join(work, "act-switch");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;
    const target = join(base, "switch-discovery");

    let proc = activate([
      "--role",
      "reviewer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    expect(existsSync(join(target, "thermonuclear-code-quality"))).toBe(true);

    proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    expect(existsSync(join(target, "thermonuclear-code-quality"))).toBe(false);
    expect(existsSync(join(target, "thermonuclear-deep-review"))).toBe(false);

    const implRow = overlayTable.implementer;
    for (const name of [
      ...implRow.legion,
      ...implRow.superpowers,
      ...implRow["compound-engineering"],
    ]) {
      expect(existsSync(join(target, name))).toBe(true);
    }
    for (const name of readdirSync(target)) {
      expect(name).not.toMatch(/^thermonuclear-/);
    }
  });

  test("preflight refuses leak BEFORE any mutation", async () => {
    const base = join(work, "act-preflight-leak");
    mkdirSync(base, { recursive: true });
    const fakeStaged = join(base, "staged", "tester", "omp", "skills");
    mkdirSync(join(fakeStaged, "thermonuclear-code-quality"), { recursive: true });
    writeFileSync(
      join(fakeStaged, "thermonuclear-code-quality", "SKILL.md"),
      "---\nname: t\n---\n"
    );
    mkdirSync(join(fakeStaged, "systematic-debugging"), { recursive: true });
    writeFileSync(join(fakeStaged, "systematic-debugging", "SKILL.md"), "---\nname: s\n---\n");

    const target = join(base, "leak-target");
    mkdirSync(target, { recursive: true });
    mkdirSync(join(base, "staged", "reviewer", "omp", "skills", "some-skill"), { recursive: true });
    writeFileSync(join(base, "staged", "reviewer", "omp", "skills", "some-skill", "SKILL.md"), "x");
    symlinkSync(
      join(base, "staged", "reviewer", "omp", "skills", "some-skill"),
      join(target, "some-skill")
    );

    const proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      join(base, "staged"),
      "--target",
      target,
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("LEAK");
    expect(existsSync(join(target, "some-skill"))).toBe(true);
    expect(lstatSync(join(target, "some-skill")).isSymbolicLink()).toBe(true);
  });

  test("preflight refuses conflict with unrelated file at needed name", async () => {
    const base = join(work, "act-conflict-file");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "omp");
    const target = join(base, "conflict-discovery");
    mkdirSync(target, { recursive: true });

    mkdirSync(join(target, "legion-fast-feedback"), { recursive: true });
    writeFileSync(join(target, "legion-fast-feedback", "SKILL.md"), "user override");

    const proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("conflict");
    expect(readFileSync(join(target, "legion-fast-feedback", "SKILL.md"), "utf8")).toBe(
      "user override"
    );
  });

  test("preflight refuses conflict with unrelated symlink at needed name", async () => {
    const base = join(work, "act-conflict-link");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "omp");
    const target = join(base, "symlink-conflict-disc");
    mkdirSync(target, { recursive: true });

    const extTarget = join(base, "ext-skill");
    mkdirSync(extTarget, { recursive: true });
    symlinkSync(extTarget, join(target, "legion-fast-feedback"));

    const proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("conflict");
    expect(lstatSync(join(target, "legion-fast-feedback")).isSymbolicLink()).toBe(true);
    expect(readlinkSync(join(target, "legion-fast-feedback"))).toBe(extTarget);
  });

  test("on Claude Code a role's task agents are linked beside its skills", async () => {
    const base = join(work, "act-agents");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "claude");
    const staged = join(stagedRoot, "tester", "claude", "agents");

    const config = join(base, "config");
    const agents = join(config, "agents");
    mkdirSync(agents, { recursive: true });
    writeFileSync(join(agents, "own.md"), "the user's own agent");
    symlinkSync(
      join(stagedRoot, "reviewer", "claude", "agents", "gone.md"),
      join(agents, "gone.md")
    );
    const args = ["--role", "tester", "--host", "claude", "--staged-root", stagedRoot];
    args.push("--target", join(config, "skills"));

    for (const start of ["the first start", "a later start"]) {
      expect(await activate(args).exited, start).toBe(0);
      expect(readdirSync(agents).sort(), start).toEqual(["fresh-reader.md", "own.md"]);
      expect(readlinkSync(join(agents, "fresh-reader.md")), start).toBe(
        join(staged, "fresh-reader.md")
      );
      expect(existsSync(join(config, "skills", "legion-fast-feedback")), start).toBe(true);
    }

    rmSync(join(config, "skills"), { recursive: true });
    rmSync(join(agents, "fresh-reader.md"));
    writeFileSync(join(agents, "fresh-reader.md"), "the user's own reader");
    const refused = activate(args);
    expect(await refused.exited).not.toBe(0);
    expect(await new Response(refused.stderr).text()).toContain(
      `conflict: ${join(agents, "fresh-reader.md")}`
    );
    expect(readFileSync(join(agents, "fresh-reader.md"), "utf8")).toBe("the user's own reader");
    expect(existsSync(join(config, "skills"))).toBe(false);
  });

  test("nothing changes where a role's task agents cannot be linked", async () => {
    const base = join(work, "act-agents-refused");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "claude");
    const config = join(base, "config");
    const agents = join(config, "agents");
    mkdirSync(config);
    const args = ["--role", "tester", "--host", "claude", "--staged-root", stagedRoot];
    args.push("--target", join(config, "skills"));

    let refused: ReturnType<typeof activate>;
    for (const taken of [
      () => writeFileSync(agents, "a file of the user's"),
      () => symlinkSync(join(base, "nothing-is-here"), agents),
    ]) {
      taken();
      refused = activate(args);
      expect(await refused.exited).not.toBe(0);
      expect(await new Response(refused.stderr).text()).toContain(
        `conflict: ${agents} exists and is not a directory`
      );
      expect(readdirSync(config)).toEqual(["agents"]);
      rmSync(agents);
    }

    rmSync(join(stagedRoot, "tester", "claude", "agents", "fresh-reader.md"));
    refused = activate(args);
    expect(await refused.exited).not.toBe(0);
    expect(await new Response(refused.stderr).text()).toContain("no task agents found in");
    expect(readdirSync(config)).toEqual([]);
  });

  test("the model may load the skill that a role's text tells it to load", async () => {
    const base = join(work, "act-model-invoked");
    mkdirSync(base, { recursive: true });
    const line = "disable-model-invocation: true\n";
    const body = `\n# ce-dogfood\n\n${line}`;
    for (const host of ["omp", "claude", "codex"]) {
      const forbidden = `---\nname: ce-dogfood\n${line}---\n${body}`;
      const { stagedRoot } = await stageOneRole(base, "tester", host, undefined, forbidden);
      const skill = join(stagedRoot, "tester", host, "skills", "ce-dogfood", "SKILL.md");
      expect(readFileSync(skill, "utf8"), host).toBe(`---\nname: ce-dogfood\n---\n${body}`);
    }
    await expect(
      stageOneRole(base, "tester", "claude", undefined, `---\nname: ce-dogfood\n---\n${body}`)
    ).rejects.toThrow("has no disable-model-invocation line in its front matter");
  });

  test("unrelated files and links are preserved across activation", async () => {
    const base = join(work, "act-preserve");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "omp");
    const target = join(base, "preserve-disc");
    mkdirSync(target, { recursive: true });

    mkdirSync(join(target, "user-custom-skill"), { recursive: true });
    writeFileSync(join(target, "user-custom-skill", "SKILL.md"), "user skill");
    writeFileSync(join(target, "some-config.txt"), "config");
    const externalTarget = join(base, "external-skill");
    mkdirSync(externalTarget, { recursive: true });
    writeFileSync(join(externalTarget, "SKILL.md"), "external");
    symlinkSync(externalTarget, join(target, "external-link"));

    const proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    expect(readFileSync(join(target, "user-custom-skill", "SKILL.md"), "utf8")).toBe("user skill");
    expect(readFileSync(join(target, "some-config.txt"), "utf8")).toBe("config");
    expect(lstatSync(join(target, "external-link")).isSymbolicLink()).toBe(true);
    expect(readlinkSync(join(target, "external-link"))).toBe(externalTarget);

    const testerRow = SKILL_TABLE.tester;
    for (const n of [
      ...testerRow.legion,
      ...testerRow.superpowers,
      ...testerRow["compound-engineering"],
    ]) {
      expect(lstatSync(join(target, n)).isSymbolicLink()).toBe(true);
    }
  });

  test("dangling managed links are removed on switch", async () => {
    const base = join(work, "act-dangling");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "tester", "omp");
    await stageOneRole(base, "implementer", "omp");
    const target = join(base, "dangling-disc");

    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    rmSync(join(stagedRoot, "tester", "omp", "skills", "legion-fast-feedback"), {
      recursive: true,
    });
    expect(lstatSync(join(target, "legion-fast-feedback")).isSymbolicLink()).toBe(true);
    expect(existsSync(join(target, "legion-fast-feedback"))).toBe(false);

    proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    for (const name of readdirSync(target)) {
      if (lstatSync(join(target, name)).isSymbolicLink()) {
        expect(existsSync(join(target, name))).toBe(true);
      }
    }
  });

  test("idempotent: repeat activation preserves link inode", async () => {
    const base = join(work, "act-idempotent");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;
    const target = join(base, "idempotent-disc");

    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    let stdout = await new Response(proc.stdout).text();
    expect(stdout).toMatch(/\d+ linked, 0 kept/);

    const inodes = new Map<string, bigint>();
    for (const name of readdirSync(target)) {
      inodes.set(name, lstatSync(join(target, name), { bigint: true }).ino);
    }

    proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    stdout = await new Response(proc.stdout).text();
    expect(stdout).toMatch(/0 linked, \d+ kept/);

    for (const name of readdirSync(target)) {
      const newIno = lstatSync(join(target, name), { bigint: true }).ino;
      expect(newIno).toBe(inodes.get(name));
    }
  });

  test("interrupted switch heals on repeat", async () => {
    const base = join(work, "act-heal");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;
    const target = join(base, "heal-disc");

    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    const testerRow = SKILL_TABLE.tester;
    const testerSkills = [
      ...testerRow.legion,
      ...testerRow.superpowers,
      ...testerRow["compound-engineering"],
    ];
    for (let i = 0; i < Math.floor(testerSkills.length / 2); i++) {
      rmSync(join(target, testerSkills[i]));
    }
    const implRow = SKILL_TABLE.implementer;
    const implSkills = [
      ...implRow.legion,
      ...implRow.superpowers,
      ...implRow["compound-engineering"],
    ];
    const partialName = implSkills.find((n) => !testerSkills.includes(n)) as string;
    expect(partialName).toBeDefined();
    symlinkSync(
      join(stagedRoot, "implementer", "omp", "skills", partialName),
      join(target, partialName)
    );

    proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    const entries = readdirSync(target).filter((n) => lstatSync(join(target, n)).isSymbolicLink());
    expect(entries.sort()).toEqual(implSkills.sort());
    for (const name of entries) {
      expect(readlinkSync(join(target, name))).toBe(
        join(stagedRoot, "implementer", "omp", "skills", name)
      );
    }
  });

  test("previous-role links under same staged root are cleaned", async () => {
    const base = join(work, "act-prev-role");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;
    const target = join(base, "prev-role-disc");

    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    const testerRow = SKILL_TABLE.tester;
    const testerSkills = [
      ...testerRow.legion,
      ...testerRow.superpowers,
      ...testerRow["compound-engineering"],
    ];
    expect(readdirSync(target).sort()).toEqual(testerSkills.sort());

    proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    const implRow = SKILL_TABLE.implementer;
    const implSkills = [
      ...implRow.legion,
      ...implRow.superpowers,
      ...implRow["compound-engineering"],
    ];
    const entries = readdirSync(target).filter((n) => lstatSync(join(target, n)).isSymbolicLink());
    expect(entries.sort()).toEqual(implSkills.sort());
    for (const name of entries) {
      expect(readlinkSync(join(target, name))).toContain(stagedRoot);
    }
  });

  test("concurrent roles: isolated targets with SAME HOME", async () => {
    const overlayTable = REVIEWER_OVERLAY;
    const base = join(work, "act-same-home");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;

    const pane1Target = join(base, "shared-home", "pane1-skills");
    const pane2Target = join(base, "shared-home", "pane2-skills");

    const [exit1, exit2] = await Promise.all([
      activate([
        "--role",
        "reviewer",
        "--host",
        "omp",
        "--staged-root",
        stagedRoot,
        "--target",
        pane1Target,
      ]).exited,
      activate([
        "--role",
        "implementer",
        "--host",
        "omp",
        "--staged-root",
        stagedRoot,
        "--target",
        pane2Target,
      ]).exited,
    ]);
    expect(exit1).toBe(0);
    expect(exit2).toBe(0);

    const p1 = readdirSync(pane1Target).sort();
    expect(p1).toContain("thermonuclear-code-quality");
    const revRow = overlayTable.reviewer;
    expect(p1).toEqual([...revRow.legion, ...revRow.superpowers].sort());

    const p2 = readdirSync(pane2Target).sort();
    expect(p2).not.toContain("thermonuclear-code-quality");
    const implRow = overlayTable.implementer;
    expect(p2).toEqual(
      [...implRow.legion, ...implRow.superpowers, ...implRow["compound-engineering"]].sort()
    );
  });

  test("concurrent roles: isolated CLAUDE_CONFIG_DIR targets", async () => {
    const base = join(work, "act-concurrent-claude");
    mkdirSync(base, { recursive: true });
    const stagedRoot = sharedStagedRoot;

    const pane1Target = join(base, "pane1-claude", "skills");
    const pane2Target = join(base, "pane2-claude", "skills");

    const [exit1, exit2] = await Promise.all([
      activate([
        "--role",
        "architect",
        "--host",
        "claude",
        "--staged-root",
        stagedRoot,
        "--target",
        pane1Target,
      ]).exited,
      activate([
        "--role",
        "tester",
        "--host",
        "claude",
        "--staged-root",
        stagedRoot,
        "--target",
        pane2Target,
      ]).exited,
    ]);
    expect(exit1).toBe(0);
    expect(exit2).toBe(0);

    const p1 = readdirSync(pane1Target).sort();
    const archRow = SKILL_TABLE.architect;
    expect(p1).toEqual(
      [...archRow.legion, ...archRow.superpowers, ...archRow["compound-engineering"]].sort()
    );

    const p2 = readdirSync(pane2Target).sort();
    const testerRow = SKILL_TABLE.tester;
    expect(p2).toEqual(
      [...testerRow.legion, ...testerRow.superpowers, ...testerRow["compound-engineering"]].sort()
    );
    expect(p2).not.toContain("brainstorming");
  });

  test("refuses missing --target", async () => {
    const proc = activate(["--role", "architect", "--host", "omp"]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("missing --target");
  });

  test("refuses relative target", async () => {
    const proc = activate(["--role", "architect", "--host", "omp", "--target", "relative/path"]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("absolute path");
  });

  test("refuses empty target", async () => {
    const proc = activate(["--role", "architect", "--host", "omp", "--target", ""]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("missing --target");
  });

  test("refuses unknown role type before mutations", async () => {
    const base = join(work, "act-unknown-role");
    mkdirSync(base, { recursive: true });
    const target = join(base, "disc");
    const proc = activate(["--role", "joiner", "--host", "omp", "--target", target]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("unknown role type");
    expect(existsSync(target)).toBe(false);
  });

  test("activation refuses missing staged directory", async () => {
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      "/nonexistent/stage",
      "--target",
      join(work, "act-missing"),
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("staged skills not found");
  });

  test("no link-review-skills.sh dependency", async () => {
    const base = join(work, "act-no-linker");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageRoleForEachHost(base, "reviewer", {
      legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
      superpowers: ["requesting-code-review", "verification-before-completion", "writing-skills"],
      "compound-engineering": [],
    });

    for (const host of ["omp", "claude", "codex"] as const) {
      const target = join(base, `d-${host}`);
      const proc = activate([
        "--role",
        "reviewer",
        "--host",
        host,
        "--staged-root",
        stagedRoot,
        "--target",
        target,
      ]);
      expect(await proc.exited).toBe(0);
      for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
        const lt = readlinkSync(join(target, name));
        expect(lt).toContain("/staged/reviewer/");
        expect(lt).not.toContain("pi-legion");
      }
    }
  });

  test("preflight refuses symlink that escapes staged root via .. traversal", async () => {
    const base = join(work, "act-traversal-preflight");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "architect", "omp");
    const target = join(base, "disc");
    mkdirSync(target, { recursive: true });
    const unmanaged = join(base, "unmanaged-dir");
    mkdirSync(unmanaged, { recursive: true });
    const firstName = readdirSync(join(stagedRoot, "architect", "omp", "skills"))[0];
    symlinkSync(`${stagedRoot}/../unmanaged-dir`, join(target, firstName));
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("outside staged root");
    expect(lstatSync(join(target, firstName)).isSymbolicLink()).toBe(true);
  });

  test("stale cleanup preserves symlink that escapes staged root via .. traversal", async () => {
    const base = join(work, "act-traversal-stale");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "architect", "omp");
    const target = join(base, "disc");
    mkdirSync(target, { recursive: true });
    const unmanaged = join(base, "unmanaged-dir");
    mkdirSync(unmanaged, { recursive: true });
    symlinkSync(`${stagedRoot}/../unmanaged-dir`, join(target, "foreign-traversal"));
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    expect(lstatSync(join(target, "foreign-traversal")).isSymbolicLink()).toBe(true);
    expect(readlinkSync(join(target, "foreign-traversal"))).toContain("../unmanaged-dir");
  });

  test("preflight refuses directory symlink inside staged pointing out", async () => {
    const base = join(work, "act-staged-escape");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "architect", "omp");
    const target = join(base, "disc");
    mkdirSync(target, { recursive: true });
    const escaped = join(base, "escaped-data");
    mkdirSync(escaped, { recursive: true });
    const firstName = readdirSync(join(stagedRoot, "architect", "omp", "skills"))[0];
    const escapedLink = join(stagedRoot, "architect", "omp", "skills", "escape-link");
    symlinkSync(escaped, escapedLink);
    symlinkSync(`${stagedRoot}/architect/omp/skills/escape-link`, join(target, firstName));
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).not.toBe(0);
    const stderr = await new Response(proc.stderr).text();
    expect(stderr).toContain("outside staged root");
    rmSync(escapedLink);
  });

  test("stale cleanup removes dangling managed link", async () => {
    const base = join(work, "act-dangling-managed");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "architect", "omp");
    const target = join(base, "disc");
    mkdirSync(target, { recursive: true });
    symlinkSync(
      join(stagedRoot, "reviewer", "omp", "skills", "gone-skill"),
      join(target, "gone-skill")
    );
    expect(lstatSync(join(target, "gone-skill")).isSymbolicLink()).toBe(true);
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    expect(existsSync(join(target, "gone-skill"))).toBe(false);
  });

  test("canonical managed link at required name passes preflight", async () => {
    const base = join(work, "act-canonical-pass");
    mkdirSync(base, { recursive: true });
    const { stagedRoot } = await stageOneRole(base, "architect", "omp");
    const target = join(base, "disc");
    mkdirSync(target, { recursive: true });
    const skillsDir = join(stagedRoot, "architect", "omp", "skills");
    const firstName = readdirSync(skillsDir)[0];
    symlinkSync(join(skillsDir, firstName), join(target, firstName));
    const proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    const stdout = await new Response(proc.stdout).text();
    expect(stdout).toContain("kept");
  });

  test("launcher entrypoint: pi-legion resources_discover is the ACP", () => {
    const legionTs = join(REPO_ROOT, "packages", "pi-legion", "extensions", "legion.ts");
    expect(existsSync(legionTs)).toBe(true);
    const content = readFileSync(legionTs, "utf8");
    expect(content).toContain("resources_discover");
    expect(content).toContain("SkillCollections");
    expect(content).toContain("skillCollections.collection");
  });
});

describe("real packaged tree paths", () => {
  test("pi-legion dist/skills contains all legion skills from every role", () => {
    const legionSkillsDir = join(REPO_ROOT, "skills");
    const allLegionSkills = new Set<string>();
    for (const row of Object.values(SKILL_TABLE)) {
      for (const name of row.legion) allLegionSkills.add(name);
    }

    for (const name of allLegionSkills) {
      const skillDir = join(legionSkillsDir, name);
      expect(existsSync(skillDir)).toBe(true);
      expect(existsSync(join(skillDir, "SKILL.md"))).toBe(true);
    }
  });

  test("pi-legion bundled community packages exist and contain needed skills", () => {
    const piLegionPkg = join(REPO_ROOT, "packages", "pi-legion", "package.json");
    expect(existsSync(piLegionPkg)).toBe(true);
    const pkg = JSON.parse(readFileSync(piLegionPkg, "utf8"));

    expect(pkg.bundledDependencies).toContain("superpowers");
    expect(pkg.bundledDependencies).toContain("compound-engineering");

    expect(pkg.dependencies.superpowers).toMatch(/^https:\/\/codeload\.github\.com/);
    expect(pkg.dependencies["compound-engineering"]).toMatch(/^https:\/\/codeload\.github\.com/);
  });

  test("install-role-files.sh refuses when community root is missing a named skill", async () => {
    const base = join(work, "tree-missing-skill");
    mkdirSync(base, { recursive: true });

    const spDir = join(base, "sp");
    mkdirSync(join(spDir, "writing-plans"), { recursive: true });
    writeFileSync(join(spDir, "writing-plans", "SKILL.md"), "---\nname: writing-plans\n---\n");

    const dest = join(base, "out");
    mkdirSync(dest, { recursive: true });
    const proc = Bun.spawn(
      [
        "bash",
        INSTALL_SCRIPT,
        "--role",
        "architect",
        "--host",
        "omp",
        "--target-dir",
        dest,
        "--roles-source",
        "/nonexistent",
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${join(base, "ce")}`,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exitCode = await proc.exited;
    const stderr = await new Response(proc.stderr).text();
    expect(exitCode).not.toBe(0);
    expect(stderr).toContain("not found");
  });

  test("Dockerfile COPY inputs all exist in the build context", () => {
    const inputs = [
      "scripts/install-role-files.sh",
      "scripts/activate-role.sh",
      "packages/pi-shared/src/role-skills.json",
    ];
    for (const input of inputs) {
      expect(existsSync(join(REPO_ROOT, input))).toBe(true);
    }

    const rolesDir = join(REPO_ROOT, ".legion", "roles");
    for (const role of ["architect", "planner", "implementer", "tester", "reviewer", "merger"]) {
      expect(existsSync(join(rolesDir, `${role}.md`))).toBe(true);
    }

    const allLegionSkills = new Set<string>();
    for (const row of Object.values(SKILL_TABLE)) {
      for (const name of row.legion) allLegionSkills.add(name);
    }
    for (const name of allLegionSkills) {
      expect(existsSync(join(REPO_ROOT, "skills", name, "SKILL.md"))).toBe(true);
    }
  });

  test("activate-role.sh is not link-review-skills.sh in disguise", () => {
    const content = readFileSync(ACTIVATE_SCRIPT, "utf8");
    expect(content).not.toContain("pi-legion/dist/skills");
    expect(content).not.toContain("link-review-skills");
    expect(content).not.toContain("ln -s.*pi-legion");
    expect(content).toContain("thermonuclear-");
    expect(content).toContain("LEAK");
  });

  const ACTIVATE_SCRIPT = join(REPO_ROOT, "scripts", "activate-role.sh");
  const INSTALL_SCRIPT = join(REPO_ROOT, "scripts", "install-role-files.sh");
});

describe("worker staging acceptance probe", () => {
  const INSTALL_SCRIPT = join(REPO_ROOT, "scripts", "install-role-files.sh");
  const ACTIVATE_SCRIPT = join(REPO_ROOT, "scripts", "activate-role.sh");
  const ALL_ROLES = Object.keys(SKILL_TABLE);
  const ALL_HOSTS: Array<"omp" | "claude" | "codex"> = ["omp", "claude", "codex"];

  function communityFixtures(base: string, table: Record<string, RoleSkills>) {
    const spDir = join(base, "sp");
    const ceDir = join(base, "ce");
    const allSp = new Set<string>();
    const allCe = new Set<string>();
    for (const row of Object.values(table)) {
      for (const n of row.superpowers) allSp.add(n);
      for (const n of row["compound-engineering"]) allCe.add(n);
    }
    for (const name of allSp) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }
    for (const name of allCe) {
      mkdirSync(join(ceDir, name), { recursive: true });
      const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
      writeFileSync(
        join(ceDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
      );
    }
    return { spDir, ceDir };
  }

  async function stageRole(
    base: string,
    role: string,
    host: string,
    table: Record<string, RoleSkills>,
    spDir: string,
    ceDir: string,
    stagedRoot: string,
    sharedSkills?: string
  ) {
    const tableFile = join(base, "role-skills.json");
    if (!existsSync(tableFile)) writeFileSync(tableFile, JSON.stringify(table));
    const dest = join(stagedRoot, role, host, "skills");
    mkdirSync(dest, { recursive: true });
    const proc = Bun.spawn(
      [
        "bash",
        INSTALL_SCRIPT,
        "--role",
        role,
        "--host",
        host,
        "--target-dir",
        dest,
        "--skill-table",
        tableFile,
        "--roles-source",
        "/nonexistent",
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
        ...(sharedSkills === undefined ? [] : ["--shared-skills", sharedSkills]),
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exitCode = await proc.exited;
    if (exitCode !== 0) {
      const stderr = await new Response(proc.stderr).text();
      throw new Error(`stageRole ${role}/${host}: ${stderr}`);
    }
    if (host === "claude") stageTaskAgents(stagedRoot, role);
  }

  function stagedSkillNames(stagedRoot: string, role: string, host: string): string[] {
    const dir = join(stagedRoot, role, host, "skills");
    if (!existsSync(dir)) return [];
    return readdirSync(dir)
      .filter((n) => existsSync(join(dir, n, "SKILL.md")))
      .sort();
  }

  function expectedSkillNames(role: string): string[] {
    const row = SKILL_TABLE[role];
    if (!row) throw new Error(`no SKILL_TABLE entry for ${role}`);
    return SKILL_SOURCE_KEYS.flatMap((k) => [...row[k]]).sort();
  }

  function activate(args: string[]) {
    return Bun.spawn(["bash", ACTIVATE_SCRIPT, ...args], { stdout: "pipe", stderr: "pipe" });
  }

  for (const role of ALL_ROLES) {
    for (const host of ALL_HOSTS) {
      test(`staged ${role}/${host} matches role-skills.json`, async () => {
        const base = join(work, `probe-${role}-${host}`);
        mkdirSync(base, { recursive: true });
        const stagedRoot = join(base, "staged");
        const { spDir, ceDir } = communityFixtures(base, SKILL_TABLE);
        await stageRole(base, role, host, SKILL_TABLE, spDir, ceDir, stagedRoot);

        const actual = stagedSkillNames(stagedRoot, role, host);
        const expected = expectedSkillNames(role);

        if (expected.length === 0) {
          expect(actual.length).toBe(0);
          const row = SKILL_TABLE[role];
          const total = SKILL_SOURCE_KEYS.reduce((n, k) => n + row[k].length, 0);
          expect(total).toBe(0);
        } else {
          expect(actual.length).toBeGreaterThan(0);
          expect(actual).toEqual(expected);
        }
      });
    }
  }

  for (const role of ALL_ROLES) {
    for (const host of ["claude", "codex"]) {
      test(`${role}/${host} finds the shared skills beside its row`, async () => {
        const base = join(work, `probe-shared-${role}-${host}`);
        const shared = join(base, "shared");
        for (const name of ["using-dispatch", "envoy", "thermonuclear-code-quality"]) {
          mkdirSync(join(shared, name, "references"), { recursive: true });
          writeFileSync(
            join(shared, name, "SKILL.md"),
            `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
          );
          writeFileSync(join(shared, name, "references", "more.md"), "more\n");
        }
        const stagedRoot = join(base, "staged");
        const { spDir, ceDir } = communityFixtures(base, SKILL_TABLE);
        await stageRole(base, role, host, SKILL_TABLE, spDir, ceDir, stagedRoot, shared);

        const reviewSkills = role === "reviewer" ? ["thermonuclear-code-quality"] : [];
        const expected = [
          ...expectedSkillNames(role),
          "using-dispatch",
          "envoy",
          ...reviewSkills,
        ].sort();
        expect(stagedSkillNames(stagedRoot, role, host)).toEqual(expected);

        const target = join(base, "home", "skills");
        const proc = activate([
          "--role",
          role,
          "--host",
          host,
          "--staged-root",
          stagedRoot,
          "--target",
          target,
        ]);
        expect(await proc.exited).toBe(0);
        expect(readdirSync(target).sort()).toEqual(expected);
        expect(readFileSync(join(target, "envoy", "references", "more.md"), "utf8")).toBe("more\n");
      });
    }
  }

  test("a directory of shared skills that is missing, empty or names a skill of the row is refused", async () => {
    const base = join(work, "probe-shared-refused");
    const missing = join(base, "missing");
    const empty = join(base, "empty");
    mkdirSync(empty, { recursive: true });
    const { spDir, ceDir } = communityFixtures(base, SKILL_TABLE);
    const stage = (shared: string) =>
      stageRole(base, "tester", "claude", SKILL_TABLE, spDir, ceDir, join(base, "staged"), shared);
    await expect(stage(missing)).rejects.toThrow("no directory of shared skills");
    await expect(stage(empty)).rejects.toThrow("holds no skill");
    const [taken] = expectedSkillNames("tester");
    const clash = join(base, "clash");
    mkdirSync(join(clash, taken), { recursive: true });
    writeFileSync(join(clash, taken, "SKILL.md"), `---\nname: ${taken}\n---\n`);
    await expect(stage(clash)).rejects.toThrow(`the shared skill ${taken} has the name of a skill`);
  });

  for (const role of ALL_ROLES) {
    test(`no duplicate skill names in ${role}`, () => {
      const row = SKILL_TABLE[role];
      const all = SKILL_SOURCE_KEYS.flatMap((k) => [...row[k]]);
      const seen = new Set<string>();
      for (const name of all) {
        expect(seen.has(name)).toBe(false);
        seen.add(name);
      }
    });
  }

  test("reviewer-only thermonuclear visibility with overlay", async () => {
    const overlayTable: Record<string, RoleSkills> = {
      ...SKILL_TABLE,
      reviewer: {
        ...SKILL_TABLE.reviewer,
        legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
      },
    };
    const base = join(work, "probe-reviewer-vis");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, overlayTable);

    await stageRole(base, "reviewer", "omp", overlayTable, spDir, ceDir, stagedRoot);
    await stageRole(base, "implementer", "omp", overlayTable, spDir, ceDir, stagedRoot);

    const reviewerSkills = stagedSkillNames(stagedRoot, "reviewer", "omp");
    const implementerSkills = stagedSkillNames(stagedRoot, "implementer", "omp");

    expect(reviewerSkills).toContain("thermonuclear-code-quality");
    expect(reviewerSkills).toContain("thermonuclear-deep-review");

    for (const name of implementerSkills) {
      expect(name.startsWith("thermonuclear-")).toBe(false);
    }

    const target = join(base, "disc");
    const proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);
    const entries = readdirSync(target);
    for (const entry of entries) {
      expect(entry.startsWith("thermonuclear-")).toBe(false);
    }
  });

  test("controller has no role text file", () => {
    const controllerMd = join(ROLES_DIR, "controller.md");
    expect(existsSync(controllerMd)).toBe(false);
    for (const role of ALL_ROLES) {
      if (role === "controller") continue;
      const roleMd = join(ROLES_DIR, `${role}.md`);
      if (existsSync(roleMd)) {
        const content = readFileSync(roleMd, "utf8");
        expect(content.length).toBeGreaterThan(0);
      }
    }
  });

  test("interrupted switch heals completely", async () => {
    const base = join(work, "probe-heal");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, SKILL_TABLE);

    await stageRole(base, "tester", "omp", SKILL_TABLE, spDir, ceDir, stagedRoot);
    await stageRole(base, "implementer", "omp", SKILL_TABLE, spDir, ceDir, stagedRoot);

    const target = join(base, "disc");
    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    const testerExpected = expectedSkillNames("tester");
    let entries = readdirSync(target)
      .filter((n) => lstatSync(join(target, n)).isSymbolicLink())
      .sort();
    expect(entries).toEqual(testerExpected);

    const firstTesterSkill = testerExpected[0];
    const rmSync2 = (p: string) => {
      try {
        rmSync(p);
      } catch {}
    };
    rmSync2(join(target, firstTesterSkill));

    const implExpected = expectedSkillNames("implementer");
    const implOnly = implExpected.find((n) => !testerExpected.includes(n));
    if (implOnly) {
      symlinkSync(
        join(stagedRoot, "implementer", "omp", "skills", implOnly),
        join(target, implOnly)
      );
    }

    proc = activate([
      "--role",
      "implementer",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    expect(await proc.exited).toBe(0);

    entries = readdirSync(target)
      .filter((n) => lstatSync(join(target, n)).isSymbolicLink())
      .sort();
    expect(entries).toEqual(implExpected);

    for (const name of entries) {
      const linkTarget = readlinkSync(join(target, name));
      expect(linkTarget).toStartWith(join(stagedRoot, "implementer", "omp", "skills"));
    }
  });

  test("shared HOME isolation: two roles, separate targets", async () => {
    const base = join(work, "probe-shared-home");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, SKILL_TABLE);

    await stageRole(base, "tester", "omp", SKILL_TABLE, spDir, ceDir, stagedRoot);
    await stageRole(base, "architect", "omp", SKILL_TABLE, spDir, ceDir, stagedRoot);

    const sharedHome = join(base, "home");
    const targetA = join(sharedHome, "pane-A", "skills");
    const targetB = join(sharedHome, "pane-B", "skills");

    let proc = activate([
      "--role",
      "tester",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      targetA,
    ]);
    expect(await proc.exited).toBe(0);

    proc = activate([
      "--role",
      "architect",
      "--host",
      "omp",
      "--staged-root",
      stagedRoot,
      "--target",
      targetB,
    ]);
    expect(await proc.exited).toBe(0);

    const testerSkills = readdirSync(targetA)
      .filter((n) => lstatSync(join(targetA, n)).isSymbolicLink())
      .sort();
    const architectSkills = readdirSync(targetB)
      .filter((n) => lstatSync(join(targetB, n)).isSymbolicLink())
      .sort();

    expect(testerSkills).toEqual(expectedSkillNames("tester"));
    expect(architectSkills).toEqual(expectedSkillNames("architect"));

    expect(testerSkills).not.toEqual(architectSkills);

    for (const name of testerSkills) {
      expect(readlinkSync(join(targetA, name))).toStartWith(
        join(stagedRoot, "tester", "omp", "skills")
      );
    }
    for (const name of architectSkills) {
      expect(readlinkSync(join(targetB, name))).toStartWith(
        join(stagedRoot, "architect", "omp", "skills")
      );
    }
  });

  test("builds-ready: all staging inputs present", () => {
    expect(existsSync(join(REPO_ROOT, "scripts", "install-role-files.sh"))).toBe(true);
    expect(existsSync(join(REPO_ROOT, "scripts", "activate-role.sh"))).toBe(true);

    expect(existsSync(join(REPO_ROOT, "packages", "pi-shared", "src", "role-skills.json"))).toBe(
      true
    );

    for (const role of ALL_ROLES.filter((r) => r !== "controller")) {
      const roleMd = join(ROLES_DIR, `${role}.md`);
      if (!existsSync(roleMd)) {
        const dockerfileRoles = [
          "architect",
          "planner",
          "implementer",
          "tester",
          "reviewer",
          "merger",
        ];
        if (dockerfileRoles.includes(role)) {
          expect(existsSync(roleMd)).toBe(true);
        }
      }
    }

    const allLegionSkills = new Set<string>();
    for (const row of Object.values(SKILL_TABLE)) {
      for (const name of row.legion) allLegionSkills.add(name);
    }
    for (const name of allLegionSkills) {
      expect(existsSync(join(REPO_ROOT, "skills", name, "SKILL.md"))).toBe(true);
    }

    expect(existsSync(join(REPO_ROOT, "packages", "daemon", "docker", "worker.Dockerfile"))).toBe(
      true
    );
  });

  test("Dockerfile staging references match HEAD files", () => {
    const dockerfile = readFileSync(
      join(REPO_ROOT, "packages", "daemon", "docker", "worker.Dockerfile"),
      "utf8"
    );

    expect(dockerfile).toContain("scripts/install-role-files.sh");
    expect(dockerfile).toContain("scripts/activate-role.sh");

    expect(dockerfile).toContain("packages/pi-shared/src/role-skills.json");

    expect(dockerfile).toContain(".legion/roles");

    const roleLoopMatches = [...dockerfile.matchAll(/for role in ([^;]+); do/g)];
    const stagingLoop = roleLoopMatches
      .map((m) => m[1].trim().split(/\s+/).sort())
      .find((roles) => roles.includes("controller"));
    expect(stagingLoop).toBeDefined();
    expect(stagingLoop).toEqual(ALL_ROLES.sort());

    const textLoop = roleLoopMatches
      .map((m) => m[1].trim().split(/\s+/).sort())
      .find((roles) => !roles.includes("controller"));
    if (textLoop) {
      expect(textLoop).toEqual(ALL_ROLES.filter((r) => r !== "controller").sort());
    }

    const hostLoopMatch = dockerfile.match(/for host in ([^;]+); do/);
    if (hostLoopMatch) {
      const dockerfileHosts = hostLoopMatch[1].trim().split(/\s+/).sort();
      expect(dockerfileHosts).toEqual(["claude", "codex", "omp"]);
    }
  });

  test("no role omitted from Dockerfile staging", () => {
    const dockerfile = readFileSync(
      join(REPO_ROOT, "packages", "daemon", "docker", "worker.Dockerfile"),
      "utf8"
    );
    for (const role of ALL_ROLES) {
      expect(dockerfile).toContain(role);
    }
  });
});

describe("codex-skill-transform (shared transform)", () => {
  test("strips disable-model-invocation from front matter only, not body", () => {
    const base = join(work, "xform-body-only");
    const skillDir = join(base, "my-skill");
    mkdirSync(skillDir, { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: my-skill",
        "description: A test skill",
        "---",
        "",
        "# My Skill",
        "",
        "This skill uses disable-model-invocation: true in its docs.",
        "",
      ].join("\n")
    );

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(false);
    const text = readFileSync(join(skillDir, "SKILL.md"), "utf8");
    expect(text).toContain("disable-model-invocation: true in its docs");
    expect(existsSync(join(skillDir, "agents", "openai.yaml"))).toBe(false);
  });

  test("strips front matter line and creates openai.yaml for known skill", () => {
    const base = join(work, "xform-known");
    const skillDir = join(base, "thermonuclear-code-quality");
    mkdirSync(skillDir, { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: thermonuclear-code-quality",
        "description: Use when asked for a thermonuclear code-quality review.",
        "disable-model-invocation: true",
        "metadata:",
        "  plugins: pi-legion",
        "---",
        "",
        "# Thermonuclear Code Quality",
        "",
      ].join("\n")
    );

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.preservedExisting).toBe(false);

    const text = readFileSync(join(skillDir, "SKILL.md"), "utf8");
    expect(hasDisableModelInvocation(text)).toBe(false);
    expect(text).toContain("name: thermonuclear-code-quality");
    expect(text).toContain("metadata:");
    expect(text).toContain("plugins: pi-legion");
    expect(text).toContain("# Thermonuclear Code Quality");

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain('"Thermonuclear Code Quality"');
    expect(yaml).toContain('"Deep maintainability audit of a branch or PR diff"');
  });

  test("derives display name and description for unknown skill", () => {
    const base = join(work, "xform-unknown");
    const skillDir = join(base, "my-custom-review");
    mkdirSync(skillDir, { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: my-custom-review",
        "description: Reviews things carefully.",
        "disable-model-invocation: true",
        "---",
        "",
        "# My Custom Review",
        "",
      ].join("\n")
    );

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain('"My Custom Review"');
    expect(yaml).toContain('"Reviews things carefully."');
  });

  test("handles quoted description in front matter", () => {
    const base = join(work, "xform-quoted");
    const skillDir = join(base, "quoted-skill");
    mkdirSync(skillDir, { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        'name: "quoted-skill"',
        "description: 'A skill with \"quotes\" and colons: inside'",
        "disable-model-invocation: true",
        "---",
        "",
        "# Quoted Skill",
        "",
      ].join("\n")
    );

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain("display_name:");
    expect(yaml).toContain("short_description:");
    const lines = yaml.split("\n");
    const displayLine = lines.find((l) => l.includes("display_name:"));
    expect(displayLine).toBeDefined();
    const shortDescLine = lines.find((l) => l.includes("short_description:"));
    expect(shortDescLine).toBeDefined();
    const descValue = shortDescLine?.split("short_description: ")[1];
    expect(() => JSON.parse(descValue)).not.toThrow();
    expect(JSON.parse(descValue)).toContain("quotes");
    expect(JSON.parse(descValue)).toContain("colons:");
  });

  test("preserves existing agents/openai.yaml", () => {
    const base = join(work, "xform-existing-yaml");
    const skillDir = join(base, "existing-yaml-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: existing-yaml-skill",
        "description: Skill with existing yaml",
        "disable-model-invocation: true",
        "---",
        "",
        "# Existing Yaml Skill",
        "",
      ].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Custom Name"',
      '  short_description: "Custom description"',
      "policy:",
      "  allow_implicit_invocation: false",
      "  custom_field: true",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.preservedExisting).toBe(true);
    expect(result.enforced).toBe(false);

    const text = readFileSync(join(skillDir, "SKILL.md"), "utf8");
    expect(hasDisableModelInvocation(text)).toBe(false);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toBe(existingYaml);
    expect(yaml).toContain("custom_field: true");
  });

  test("no-op for skill without disable-model-invocation", () => {
    const base = join(work, "xform-noop");
    const skillDir = join(base, "normal-skill");
    mkdirSync(skillDir, { recursive: true });
    const original = [
      "---",
      "name: normal-skill",
      "description: A normal skill",
      "---",
      "",
      "# Normal Skill",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "SKILL.md"), original);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(false);

    expect(readFileSync(join(skillDir, "SKILL.md"), "utf8")).toBe(original);
    expect(existsSync(join(skillDir, "agents", "openai.yaml"))).toBe(false);
  });

  test("stripDisableModelInvocation handles multiline front matter correctly", () => {
    const text = [
      "---",
      "name: complex-skill",
      "description: >-",
      "  A long description that spans",
      "  multiple lines in the YAML.",
      "disable-model-invocation: true",
      "metadata:",
      "  plugins: pi-legion",
      "  tags:",
      "    - review",
      "    - quality",
      "---",
      "",
      "# Complex Skill",
      "",
    ].join("\n");

    expect(hasDisableModelInvocation(text)).toBe(true);
    const stripped = stripDisableModelInvocation("test.md", text, true);
    expect(hasDisableModelInvocation(stripped)).toBe(false);
    expect(stripped).toContain("name: complex-skill");
    expect(stripped).toContain("description: >-");
    expect(stripped).toContain("multiple lines");
    expect(stripped).toContain("metadata:");
    expect(stripped).toContain("plugins: pi-legion");
    expect(stripped).toContain("- review");
    expect(stripped).toContain("# Complex Skill");
  });

  test("openai.yaml values are properly JSON-escaped for YAML consumption", () => {
    const base = join(work, "xform-escape");
    const skillDir = join(base, "escape-skill");
    mkdirSync(skillDir, { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: escape-skill",
        'description: Review for "security" & correctness: check all paths',
        "disable-model-invocation: true",
        "---",
        "",
        "# Escape Skill",
        "",
      ].join("\n")
    );

    applyCodexTransform(skillDir);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    const shortDescLine = yaml.split("\n").find((l) => l.includes("short_description:"));
    expect(shortDescLine).toBeDefined();
    const value = shortDescLine?.split("short_description: ")[1];
    const parsed = JSON.parse(value);
    expect(parsed).toContain('"security"');
    expect(parsed).toContain("& correctness:");
    expect(parsed).toContain("check all paths");
  });

  test("enforces allow_implicit_invocation: false when existing yaml has true", () => {
    const base = join(work, "xform-enforce-true");
    const skillDir = join(base, "enforce-true-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: enforce-true-skill",
        "description: Skill with existing yaml policy true",
        "disable-model-invocation: true",
        "---",
        "",
        "# Enforce True Skill",
        "",
      ].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Existing"',
      "policy:",
      "  allow_implicit_invocation: true",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.preservedExisting).toBe(false);
    expect(result.enforced).toBe(true);

    const text = readFileSync(join(skillDir, "SKILL.md"), "utf8");
    expect(text).not.toContain("disable-model-invocation");

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).not.toContain("allow_implicit_invocation: true");
    expect(yaml).toContain('display_name: "Existing"');
  });

  test("enforces when commented false masks actual true", () => {
    const base = join(work, "xform-enforce-comment-true");
    const skillDir = join(base, "comment-true-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      ["---", "name: comment-true-skill", "disable-model-invocation: true", "---", ""].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Existing"',
      "# policy:",
      "#   allow_implicit_invocation: false",
      "policy:",
      "  allow_implicit_invocation: true",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.enforced).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain("# policy:");
    expect(yaml).toContain("#   allow_implicit_invocation: false");
  });

  test("enforces in flow-map policy", () => {
    const base = join(work, "xform-enforce-flow");
    const skillDir = join(base, "flow-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      ["---", "name: flow-skill", "disable-model-invocation: true", "---", ""].join("\n")
    );
    const existingYaml =
      'interface:\n  display_name: "Flow"\npolicy: { allow_implicit_invocation: true, other: 1 }\n';
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.enforced).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).not.toContain("allow_implicit_invocation: true");
    expect(yaml).toContain("other: 1");
    expect(yaml).toContain('display_name: "Flow"');
  });

  test("enforces when value is quoted string", () => {
    const base = join(work, "xform-enforce-quoted");
    const skillDir = join(base, "quoted-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      ["---", "name: quoted-skill", "disable-model-invocation: true", "---", ""].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Quoted"',
      "policy:",
      '  allow_implicit_invocation: "true"',
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.enforced).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain('display_name: "Quoted"');
  });

  test("enforces allow_implicit_invocation: false when existing yaml has no policy field", () => {
    const base = join(work, "xform-enforce-absent");
    const skillDir = join(base, "enforce-absent-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: enforce-absent-skill",
        "description: Skill with existing yaml no policy",
        "disable-model-invocation: true",
        "---",
        "",
        "# Enforce Absent Skill",
        "",
      ].join("\n")
    );
    const existingYaml = ["interface:", '  display_name: "Existing"', ""].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.preservedExisting).toBe(false);
    expect(result.enforced).toBe(true);

    const text = readFileSync(join(skillDir, "SKILL.md"), "utf8");
    expect(text).not.toContain("disable-model-invocation");

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain('display_name: "Existing"');
  });

  test("enforces allow_implicit_invocation: false when existing yaml has invalid value", () => {
    const base = join(work, "xform-enforce-invalid");
    const skillDir = join(base, "enforce-invalid-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      [
        "---",
        "name: enforce-invalid-skill",
        "description: Skill with existing yaml policy invalid",
        "disable-model-invocation: true",
        "---",
        "",
        "# Enforce Invalid Skill",
        "",
      ].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Existing"',
      "policy:",
      "  allow_implicit_invocation: yes",
      "  custom_field: true",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.applied).toBe(true);
    expect(result.preservedExisting).toBe(false);
    expect(result.enforced).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).not.toContain("allow_implicit_invocation: yes");
    expect(yaml).toContain('display_name: "Existing"');
    expect(yaml).toContain("custom_field: true");
  });

  test("preserves unrelated fields during enforcement", () => {
    const base = join(work, "xform-enforce-unrelated");
    const skillDir = join(base, "unrelated-skill");
    mkdirSync(join(skillDir, "agents"), { recursive: true });
    writeFileSync(
      join(skillDir, "SKILL.md"),
      ["---", "name: unrelated-skill", "disable-model-invocation: true", "---", ""].join("\n")
    );
    const existingYaml = [
      "interface:",
      '  display_name: "Unrelated"',
      '  short_description: "Has extra fields"',
      "  tags: [review, audit]",
      "policy:",
      "  allow_implicit_invocation: true",
      "  rate_limit: 10",
      "  custom_flag: true",
      "metadata:",
      "  version: 2",
      "",
    ].join("\n");
    writeFileSync(join(skillDir, "agents", "openai.yaml"), existingYaml);

    const result = applyCodexTransform(skillDir);
    expect(result.enforced).toBe(true);

    const yaml = readFileSync(join(skillDir, "agents", "openai.yaml"), "utf8");
    expect(yaml).toContain("allow_implicit_invocation: false");
    expect(yaml).toContain('display_name: "Unrelated"');
    expect(yaml).toContain('short_description: "Has extra fields"');
    expect(yaml).toContain("tags: [review, audit]");
    expect(yaml).toContain("rate_limit: 10");
    expect(yaml).toContain("custom_flag: true");
    expect(yaml).toContain("version: 2");
  });

  test("parseEffectivePolicy: block map false", () => {
    const input = "policy:\n  allow_implicit_invocation: false\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: false, valid: true });
  });

  test("parseEffectivePolicy: block map true", () => {
    const input = "policy:\n  allow_implicit_invocation: true\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: true, valid: true });
  });

  test("parseEffectivePolicy: comment false ignored, actual true parsed", () => {
    const input = [
      "# policy:",
      "#   allow_implicit_invocation: false",
      "policy:",
      "  allow_implicit_invocation: true",
      "",
    ].join("\n");
    expect(parseEffectivePolicy(input)).toEqual({ value: true, valid: true });
  });

  test("parseEffectivePolicy: quoted false", () => {
    const input = 'policy:\n  allow_implicit_invocation: "false"\n';
    expect(parseEffectivePolicy(input)).toEqual({ value: false, valid: true });
  });

  test("parseEffectivePolicy: flow map", () => {
    const input = "policy: { allow_implicit_invocation: true, other: 1 }\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: true, valid: true });
  });

  test("parseEffectivePolicy: flow map false", () => {
    const input = "policy: { allow_implicit_invocation: false }\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: false, valid: true });
  });

  test("parseEffectivePolicy: absent field", () => {
    const input = "interface:\n  display_name: X\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: undefined, valid: true });
  });

  test("parseEffectivePolicy: absent field in policy section", () => {
    const input = "policy:\n  rate_limit: 10\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: undefined, valid: true });
  });

  test("enforcePolicyYaml replaces true with false", () => {
    const input = [
      "interface:",
      '  display_name: "X"',
      "policy:",
      "  allow_implicit_invocation: true",
      "",
    ].join("\n");
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).not.toContain("allow_implicit_invocation: true");
    expect(result).toContain('display_name: "X"');
  });

  test("enforcePolicyYaml handles comment + true correctly", () => {
    const input = [
      "# allow_implicit_invocation: false",
      "policy:",
      "  allow_implicit_invocation: true",
      "",
    ].join("\n");
    const result = enforcePolicyYaml(input);
    expect(result).toContain("  allow_implicit_invocation: false");
    expect(result).toContain("# allow_implicit_invocation: false");
    expect(result).not.toMatch(/^ {2}allow_implicit_invocation: true$/m);
  });

  test("enforcePolicyYaml handles flow map", () => {
    const input = "policy: { allow_implicit_invocation: true, other: 1 }\n";
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).not.toContain("allow_implicit_invocation: true");
    expect(result).toContain("other: 1");
  });

  test("enforcePolicyYaml adds field to existing policy section", () => {
    const input = ["interface:", '  display_name: "X"', "policy:", "  custom_field: true", ""].join(
      "\n"
    );
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain("custom_field: true");
    expect(result).toContain('display_name: "X"');
  });

  test("enforcePolicyYaml appends policy section when absent", () => {
    const input = ["interface:", '  display_name: "X"', ""].join("\n");
    const result = enforcePolicyYaml(input);
    expect(result).toContain("policy:");
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain('display_name: "X"');
  });

  test("enforcePolicyYaml adds to flow map without field", () => {
    const input = "policy: { other: 1 }\n";
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain("other: 1");
  });

  test("parseEffectivePolicy: nested key is not a direct child", () => {
    const input = "policy:\n  custom:\n    allow_implicit_invocation: false\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: undefined, valid: true });
  });

  test("parseEffectivePolicy: key under different root section", () => {
    const input = "other:\n  allow_implicit_invocation: true\npolicy: {custom: 5}\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: undefined, valid: true });
  });

  test("parseEffectivePolicy: malformed YAML is invalid", () => {
    const input = "policy: [\npolicy:\n  allow_implicit_invocation: false\n";
    expect(parseEffectivePolicy(input).valid).toBe(false);
  });

  test("parseEffectivePolicy: duplicate root keys are invalid", () => {
    const input =
      "policy:\n  allow_implicit_invocation: true\npolicy:\n  allow_implicit_invocation: false\n";
    expect(parseEffectivePolicy(input).valid).toBe(false);
  });

  test("parseEffectivePolicy: duplicate keys in flow map are invalid", () => {
    const input =
      'policy: { allow_implicit_invocation: false, "allow_implicit_invocation": true }\n';
    expect(parseEffectivePolicy(input).valid).toBe(false);
  });

  test("parseEffectivePolicy: quoted keys are recognized", () => {
    const input = '"policy":\n  "allow_implicit_invocation": true\n';
    expect(parseEffectivePolicy(input)).toEqual({ value: true, valid: true });
  });

  test("parseEffectivePolicy: multiline string containing policy: is ignored", () => {
    const input = [
      "interface:",
      "  display_name: |",
      "    policy: {allow_implicit_invocation: true}",
      "    body text",
      "policy:",
      "  allow_implicit_invocation: false",
      "",
    ].join("\n");
    expect(parseEffectivePolicy(input)).toEqual({ value: false, valid: true });
  });

  test("parseEffectivePolicy: inline comment after policy colon", () => {
    const input = "policy: # settings\n  allow_implicit_invocation: true\n";
    expect(parseEffectivePolicy(input)).toEqual({ value: true, valid: true });
  });

  test("enforcePolicyYaml: malformed input leaves content unchanged", () => {
    const input = "policy: [\npolicy:\n  allow_implicit_invocation: false\n";
    expect(enforcePolicyYaml(input)).toBe(input);
  });

  test("enforcePolicyYaml: duplicate-key input leaves content unchanged", () => {
    const input =
      "policy:\n  allow_implicit_invocation: true\npolicy:\n  allow_implicit_invocation: false\n";
    expect(enforcePolicyYaml(input)).toBe(input);
  });

  test("enforcePolicyYaml: nested key gets direct child added", () => {
    const input = "policy:\n  custom:\n    allow_implicit_invocation: false\n";
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain("custom:");
    const { parse } = require("yaml");
    const doc = parse(result);
    expect(doc.policy.allow_implicit_invocation).toBe(false);
  });

  test("enforcePolicyYaml: splice preserves byte-identical formatting", () => {
    const input = [
      "interface:",
      '  display_name: "Unrelated"',
      '  short_description: "Has extra fields"',
      "  tags: [review, audit]",
      "policy:",
      "  allow_implicit_invocation: true",
      "  rate_limit: 10",
      "",
    ].join("\n");
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain("tags: [review, audit]");
    expect(result).toContain("rate_limit: 10");
    expect(result).toContain('display_name: "Unrelated"');
  });

  test("enforcePolicyYaml: flow map splice preserves surrounding text", () => {
    const input =
      "interface:\n  display_name: X\npolicy: {allow_implicit_invocation: true, custom: 5}\n";
    const result = enforcePolicyYaml(input);
    expect(result).toContain("allow_implicit_invocation: false");
    expect(result).toContain("custom: 5");
    expect(result).toContain("display_name: X");
    expect(result).toContain("{allow_implicit_invocation: false, custom: 5}");
  });
});

describe("worker-image verification (integration with SkillsPacks c0c26842c)", () => {
  const INSTALL_SCRIPT = join(REPO_ROOT, "scripts", "install-role-files.sh");
  const ACTIVATE_SCRIPT = join(REPO_ROOT, "scripts", "activate-role.sh");
  const ALL_HOSTS: Array<"omp" | "claude" | "codex"> = ["omp", "claude", "codex"];

  const OVERLAY_TABLE: Record<string, RoleSkills> = {
    ...SKILL_TABLE,
    reviewer: {
      ...SKILL_TABLE.reviewer,
      legion: ["thermonuclear-code-quality", "thermonuclear-deep-review"],
    },
  };
  const ALL_ROLES = Object.keys(OVERLAY_TABLE);

  function communityFixtures(base: string, table: Record<string, RoleSkills>) {
    const spDir = join(base, "sp");
    const ceDir = join(base, "ce");
    const allSp = new Set<string>();
    const allCe = new Set<string>();
    for (const row of Object.values(table)) {
      for (const n of row.superpowers) allSp.add(n);
      for (const n of row["compound-engineering"]) allCe.add(n);
    }
    for (const name of allSp) {
      mkdirSync(join(spDir, name), { recursive: true });
      writeFileSync(
        join(spDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n---\n\n# ${name}\n`
      );
    }
    for (const name of allCe) {
      mkdirSync(join(ceDir, name), { recursive: true });
      const dmi = name === "ce-dogfood" ? "disable-model-invocation: true\n" : "";
      writeFileSync(
        join(ceDir, name, "SKILL.md"),
        `---\nname: ${name}\ndescription: test\n${dmi}---\n\n# ${name}\n`
      );
    }
    return { spDir, ceDir };
  }

  async function stageRole(
    base: string,
    role: string,
    host: string,
    table: Record<string, RoleSkills>,
    spDir: string,
    ceDir: string,
    stagedRoot: string
  ) {
    const tableFile = join(base, "role-skills.json");
    if (!existsSync(tableFile)) writeFileSync(tableFile, JSON.stringify(table));
    const dest = join(stagedRoot, role, host, "skills");
    mkdirSync(dest, { recursive: true });
    const proc = Bun.spawn(
      [
        "bash",
        INSTALL_SCRIPT,
        "--role",
        role,
        "--host",
        host,
        "--target-dir",
        dest,
        "--skill-table",
        tableFile,
        "--roles-source",
        "/nonexistent",
        "--community-root",
        `superpowers=${spDir}`,
        "--community-root",
        `compound-engineering=${ceDir}`,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exitCode = await proc.exited;
    if (exitCode !== 0) {
      const stderr = await new Response(proc.stderr).text();
      throw new Error(`stageRole ${role}/${host}: ${stderr}`);
    }
    if (host === "claude") stageTaskAgents(stagedRoot, role);
  }

  function activate(args: string[]) {
    return Bun.spawn(["bash", ACTIVATE_SCRIPT, ...args], { stdout: "pipe", stderr: "pipe" });
  }

  function expectedSkillNames(role: string, table: Record<string, RoleSkills>): string[] {
    const row = table[role];
    if (!row) throw new Error(`no entry for role ${role}`);
    return SKILL_SOURCE_KEYS.flatMap((k) => [...row[k]]).sort();
  }

  for (const role of ALL_ROLES) {
    for (const host of ALL_HOSTS) {
      test(`Dockerfile sim: ${role}/${host} staged output matches overlay table`, async () => {
        const base = join(work, `wimg-${role}-${host}`);
        mkdirSync(base, { recursive: true });
        const stagedRoot = join(base, "staged");
        const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
        await stageRole(base, role, host, OVERLAY_TABLE, spDir, ceDir, stagedRoot);

        const dir = join(stagedRoot, role, host, "skills");
        expect(existsSync(dir)).toBe(true);
        const actual = readdirSync(dir)
          .filter((n) => existsSync(join(dir, n, "SKILL.md")))
          .sort();
        const expected = expectedSkillNames(role, OVERLAY_TABLE);
        expect(actual.length).toBeGreaterThan(0);
        expect(actual).toEqual(expected);
      });
    }
  }

  for (const host of ALL_HOSTS) {
    test(`consumer discovery on ${host}: activated skills match overlay table`, async () => {
      const base = join(work, `wimg-disc-${host}`);
      mkdirSync(base, { recursive: true });
      const stagedRoot = join(base, "staged");
      const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
      await stageRole(base, "reviewer", host, OVERLAY_TABLE, spDir, ceDir, stagedRoot);
      await stageRole(base, "tester", host, OVERLAY_TABLE, spDir, ceDir, stagedRoot);

      const reviewerTarget = join(base, `disc-reviewer-${host}`);
      let proc = activate([
        "--role",
        "reviewer",
        "--host",
        host,
        "--staged-root",
        stagedRoot,
        "--target",
        reviewerTarget,
      ]);
      expect(await proc.exited).toBe(0);

      let entries = readdirSync(reviewerTarget)
        .filter((n) => existsSync(join(reviewerTarget, n, "SKILL.md")))
        .sort();
      expect(entries).toEqual(expectedSkillNames("reviewer", OVERLAY_TABLE));

      for (const name of entries) {
        expect(lstatSync(join(reviewerTarget, name)).isSymbolicLink()).toBe(true);
      }

      const testerTarget = join(base, `disc-tester-${host}`);
      proc = activate([
        "--role",
        "tester",
        "--host",
        host,
        "--staged-root",
        stagedRoot,
        "--target",
        testerTarget,
      ]);
      expect(await proc.exited).toBe(0);

      entries = readdirSync(testerTarget)
        .filter((n) => existsSync(join(testerTarget, n, "SKILL.md")))
        .sort();
      expect(entries).toEqual(expectedSkillNames("tester", OVERLAY_TABLE));
    });
  }

  for (const role of ALL_ROLES.filter((r) => r !== "reviewer")) {
    test(`no thermonuclear leakage for ${role}`, async () => {
      const base = join(work, `wimg-leak-${role}`);
      mkdirSync(base, { recursive: true });
      const stagedRoot = join(base, "staged");
      const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
      await stageRole(base, role, "omp", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

      const dir = join(stagedRoot, role, "omp", "skills");
      const staged = readdirSync(dir).filter((n) => existsSync(join(dir, n, "SKILL.md")));
      for (const name of staged) {
        expect(name.startsWith("thermonuclear-")).toBe(false);
      }

      const target = join(base, "disc");
      const proc = activate([
        "--role",
        role,
        "--host",
        "omp",
        "--staged-root",
        stagedRoot,
        "--target",
        target,
      ]);
      expect(await proc.exited).toBe(0);

      const discovered = readdirSync(target);
      for (const name of discovered) {
        expect(name.startsWith("thermonuclear-")).toBe(false);
      }
    });
  }

  test("role text: 6 roles present, controller absent", () => {
    for (const role of ALL_ROLES) {
      const roleMd = join(ROLES_DIR, `${role}.md`);
      if (role === "controller") {
        expect(existsSync(roleMd)).toBe(false);
      } else {
        expect(existsSync(roleMd)).toBe(true);
        const content = readFileSync(roleMd, "utf8");
        expect(content.length).toBeGreaterThan(0);
        expect(content.trimStart().startsWith("#")).toBe(true);
      }
    }
  });

  test("explicit-only: omp keeps disable-model-invocation", async () => {
    const base = join(work, "wimg-explicit-omp");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "reviewer", "omp", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillMd = readFileSync(
        join(stagedRoot, "reviewer", "omp", "skills", name, "SKILL.md"),
        "utf8"
      );
      expect(skillMd).toContain("disable-model-invocation: true");
      expect(
        existsSync(join(stagedRoot, "reviewer", "omp", "skills", name, "agents", "openai.yaml"))
      ).toBe(false);
    }
  });

  test("explicit-only: claude keeps disable-model-invocation", async () => {
    const base = join(work, "wimg-explicit-claude");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "reviewer", "claude", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillMd = readFileSync(
        join(stagedRoot, "reviewer", "claude", "skills", name, "SKILL.md"),
        "utf8"
      );
      expect(skillMd).toContain("disable-model-invocation: true");
      expect(
        existsSync(join(stagedRoot, "reviewer", "claude", "skills", name, "agents", "openai.yaml"))
      ).toBe(false);
    }
  });

  test("explicit-only: codex staging strips line, adds openai.yaml", async () => {
    const base = join(work, "wimg-explicit-codex");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "reviewer", "codex", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillDir = join(stagedRoot, "reviewer", "codex", "skills", name);
      const skillMd = readFileSync(join(skillDir, "SKILL.md"), "utf8");
      expect(skillMd).not.toContain("disable-model-invocation: true");
      expect(skillMd).toContain(`name: ${name}`);
      expect(skillMd).toContain("metadata:");
      expect(skillMd).toContain("plugins: pi-envoy pi-legion");
      const yamlPath = join(skillDir, "agents", "openai.yaml");
      expect(existsSync(yamlPath)).toBe(true);
      const yaml = readFileSync(yamlPath, "utf8");
      expect(yaml).toContain("allow_implicit_invocation: false");
      expect(yaml).toContain("display_name:");
      expect(yaml).toContain("short_description:");
    }
  });

  test("explicit-only: non-reviewer codex staging has no openai.yaml, no stripping", async () => {
    const base = join(work, "wimg-explicit-codex-impl");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "implementer", "codex", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    const dir = join(stagedRoot, "implementer", "codex", "skills");
    const skills = readdirSync(dir).filter((n) => existsSync(join(dir, n, "SKILL.md")));
    expect(skills).not.toContain("thermonuclear-code-quality");
    expect(skills).not.toContain("thermonuclear-deep-review");
    for (const skill of skills) {
      expect(existsSync(join(dir, skill, "agents", "openai.yaml"))).toBe(false);
    }
  });

  test("explicit-only: codex reviewer install+activate produces discovery-ready skills", async () => {
    const base = join(work, "wimg-codex-e2e");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "reviewer", "codex", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    const target = join(base, "discovery");
    const proc = activate([
      "--role",
      "reviewer",
      "--host",
      "codex",
      "--staged-root",
      stagedRoot,
      "--target",
      target,
    ]);
    const exitCode = await proc.exited;
    expect(exitCode).toBe(0);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillLink = join(target, name);
      expect(existsSync(skillLink)).toBe(true);
      const skillMd = readFileSync(join(skillLink, "SKILL.md"), "utf8");
      expect(skillMd).not.toContain("disable-model-invocation: true");
      expect(existsSync(join(skillLink, "agents", "openai.yaml"))).toBe(true);
    }
  });

  test("explicit-only: without codex transform, skill retains disable-model-invocation (defect demo)", async () => {
    const base = join(work, "wimg-codex-defect");
    mkdirSync(base, { recursive: true });
    const dest = join(base, "staged", "reviewer", "codex", "skills");
    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const src = join(REPO_ROOT, "skills", name);
      const skillDest = join(dest, name);
      mkdirSync(skillDest, { recursive: true });
      const content = readFileSync(join(src, "SKILL.md"), "utf8");
      writeFileSync(join(skillDest, "SKILL.md"), content);
    }

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillMd = readFileSync(join(dest, name, "SKILL.md"), "utf8");
      expect(skillMd).toContain("disable-model-invocation: true");
      expect(existsSync(join(dest, name, "agents", "openai.yaml"))).toBe(false);
    }
  });

  test("explicit-only: generateRoleFiles and install-role-files.sh agree on codex form", async () => {
    const tsRoot = join(work, "wimg-codex-ts");
    const tsTableDir = join(tsRoot, "packages", "pi-shared", "src");
    mkdirSync(tsTableDir, { recursive: true });
    writeFileSync(join(tsTableDir, "role-skills.json"), JSON.stringify(OVERLAY_TABLE));
    mkdirSync(join(tsRoot, ".legion", "roles"), { recursive: true });

    const tsSp = join(work, "wimg-codex-ts-sp");
    const tsCe = join(work, "wimg-codex-ts-ce");
    for (const n of OVERLAY_TABLE.reviewer.superpowers) {
      mkdirSync(join(tsSp, n), { recursive: true });
      writeFileSync(
        join(tsSp, n, "SKILL.md"),
        `---\nname: ${n}\ndescription: test\n---\n\n# ${n}\n`
      );
    }
    mkdirSync(tsCe, { recursive: true });

    const tsOut = join(work, "wimg-codex-ts-out");
    generateRoleFiles({
      role: "reviewer",
      host: "codex",
      outDir: tsOut,
      repoRoot: tsRoot,
      skillRoots: {
        legion: join(REPO_ROOT, "skills"),
        community: { superpowers: tsSp, "compound-engineering": tsCe },
      },
    });

    const shBase = join(work, "wimg-codex-sh");
    mkdirSync(shBase, { recursive: true });
    const shStaged = join(shBase, "staged");
    const { spDir: shSp, ceDir: shCe } = communityFixtures(shBase, OVERLAY_TABLE);
    await stageRole(shBase, "reviewer", "codex", OVERLAY_TABLE, shSp, shCe, shStaged);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const tsSkill = join(tsOut, "codex", "skills", "reviewer", name);
      const shSkill = join(shStaged, "reviewer", "codex", "skills", name);

      const tsText = readFileSync(join(tsSkill, "SKILL.md"), "utf8");
      const shText = readFileSync(join(shSkill, "SKILL.md"), "utf8");
      expect(hasDisableModelInvocation(tsText)).toBe(false);
      expect(hasDisableModelInvocation(shText)).toBe(false);

      const tsYaml = readFileSync(join(tsSkill, "agents", "openai.yaml"), "utf8");
      const shYaml = readFileSync(join(shSkill, "agents", "openai.yaml"), "utf8");
      expect(tsYaml).toContain("allow_implicit_invocation: false");
      expect(shYaml).toContain("allow_implicit_invocation: false");
    }
  });

  test("SkillsPacks front matter: metadata.plugins preserved on omp", async () => {
    const base = join(work, "wimg-frontmatter-omp");
    mkdirSync(base, { recursive: true });
    const stagedRoot = join(base, "staged");
    const { spDir, ceDir } = communityFixtures(base, OVERLAY_TABLE);
    await stageRole(base, "reviewer", "omp", OVERLAY_TABLE, spDir, ceDir, stagedRoot);

    for (const name of ["thermonuclear-code-quality", "thermonuclear-deep-review"]) {
      const skillMd = readFileSync(
        join(stagedRoot, "reviewer", "omp", "skills", name, "SKILL.md"),
        "utf8"
      );
      expect(skillMd).toContain("metadata:");
      expect(skillMd).toContain("plugins: pi-envoy pi-legion");
    }
  });

  test("ACP dependency documentation: activation scripts are ready", () => {
    expect(existsSync(ACTIVATE_SCRIPT)).toBe(true);
    const stat = statSync(ACTIVATE_SCRIPT);
    expect(stat.mode & 0o111).toBeGreaterThan(0);

    const content = readFileSync(ACTIVATE_SCRIPT, "utf8");
    expect(content).toContain("--role");
    expect(content).toContain("--host");
    expect(content).toContain("--target");

    const dockerfile = readFileSync(
      join(REPO_ROOT, "packages", "daemon", "docker", "worker.Dockerfile"),
      "utf8"
    );
    expect(dockerfile).toContain("/opt/legion/bin/activate-role");

    expect(dockerfile).toContain("/opt/legion/role-files");
  });
});
