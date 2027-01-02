import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { readSkillTable, SKILL_SOURCE_KEYS } from "./generate-role-files";
import { pluginSkills } from "./plugin-skills";

const REPO_ROOT = resolve(import.meta.dir, "..");
const HOSTS = ["claude", "codex", "omp"];
const REVIEW_SKILLS = ["thermonuclear-code-quality", "thermonuclear-deep-review"];

async function run(
  command: readonly string[],
  cwd: string,
  env: Record<string, string | undefined> = process.env
): Promise<string> {
  const proc = Bun.spawn([...command], { cwd, env, stdout: "pipe", stderr: "pipe" });
  const [code, out, err] = await Promise.all([
    proc.exited,
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
  ]);
  if (code !== 0) throw new Error(`${command.join(" ")} exited ${code}: ${err}`);
  return out.trim();
}

const work = mkdtempSync(join(tmpdir(), "stage-role-files-test-"));
const staged = join(work, "role-files");
afterAll(() => {
  rmSync(work, { recursive: true, force: true });
});
await run([join(REPO_ROOT, "scripts", "stage-role-files.sh"), staged], REPO_ROOT);

test("each role has its row, the skills of the dispatch command and its task agents for each program", () => {
  const table = readSkillTable(REPO_ROOT);
  expect(readdirSync(staged).sort()).toEqual(Object.keys(table).sort());
  const shared = [
    ...pluginSkills(join(REPO_ROOT, "skills"), "pi-dispatch"),
    "agent-secrets",
    "envoy",
  ];
  const agents = readdirSync(join(REPO_ROOT, "packages", "pi-legion", "agents")).sort();
  for (const [role, row] of Object.entries(table)) {
    expect(readdirSync(join(staged, role)).sort(), role).toEqual(HOSTS);
    const skills = [
      ...SKILL_SOURCE_KEYS.flatMap((key) => row[key]),
      ...shared,
      ...(role === "reviewer" ? REVIEW_SKILLS : []),
    ];
    for (const host of HOSTS) {
      const files = join(staged, role, host);
      expect(readdirSync(join(files, "skills")).sort(), `${role}/${host}`).toEqual(skills.sort());
      for (const skill of skills) {
        const text = readFileSync(join(files, "skills", skill, "SKILL.md"), "utf8");
        expect(text, `${role}/${host}/${skill}`).toContain(`\nname: ${skill}\n`);
      }
      const expected = host === "codex" ? ["skills"] : ["agents", "skills"];
      expect(readdirSync(files).sort(), `${role}/${host}`).toEqual(expected);
      if (host !== "codex") {
        expect(readdirSync(join(files, "agents")).sort(), `${role}/${host}`).toEqual(agents);
      }
    }
  }
});

test.each(HOSTS)(
  "on %s the implementer's task-start runs the task-brief of another skill by its path",
  async (host) => {
    const repo = join(work, `task-start-${host}`);
    mkdirSync(repo);
    const env = { PATH: process.env.PATH, HOME: repo, GIT_CONFIG_NOSYSTEM: "1" };
    const git = ["git", "-c", "user.name=t", "-c", "user.email=t@example.com"];
    await run([...git, "init", "-q"], repo, env);
    writeFileSync(join(repo, "plan.md"), "# Plan\n\n### Task 1: Say hello\n\nRun `true`.\n");
    await run([...git, "add", "plan.md"], repo, env);
    await run([...git, "commit", "-q", "-m", "plan"], repo, env);
    const head = await run([...git, "rev-parse", "HEAD"], repo, env);
    const skills = join(staged, "implementer", host, "skills");
    const taskStart = join(skills, "executing-plans", "scripts", "task-start");
    const printed = /^brief: (.+)\nbase: ([0-9a-f]{40})$/.exec(
      await run([taskStart, "plan.md", "1"], repo, env)
    );
    expect(printed?.[2]).toBe(head);
    expect(readFileSync(printed?.[1] as string, "utf8")).toContain("### Task 1: Say hello");
  }
);
