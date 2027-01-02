import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { AGENT_HOSTS, roleAgent, writeRoleAgents } from "./role-agents";

const REPO_ROOT = resolve(import.meta.dir, "..");
const AGENTS = join(REPO_ROOT, "packages", "pi-legion", "agents");
const ROLES = ["architect", "controller", "implementer", "merger", "planner", "reviewer", "tester"];

let out: string;

beforeAll(() => {
  out = mkdtempSync(join(tmpdir(), "role-agents-test-"));
  writeRoleAgents(out);
});
afterAll(() => {
  rmSync(out, { recursive: true, force: true });
});

const skills: Readonly<Record<string, string>> = {
  "legion-retro": "---\nname: legion-retro\n---\n\n# Retro\n",
  "legion-fast-feedback": "---\nname: legion-fast-feedback\n---\n\n# Feedback\n",
  "deep-audit": "---\nname: deep-audit\ndisable-model-invocation: true\n---\n\n# The rubric\n",
};
const skill = (name: string) => skills[name] as string;

// If this test fails because it is brittle, delete it.
test("an agent's tools take Claude Code's names, and its autoloaded skills its skills field", () => {
  const source = [
    "---",
    "name: worker",
    "description: |",
    "  Two lines",
    "  of description.",
    "# a comment about the model role",
    'model: ["@deep"]',
    "tools: read, glob, grep, bash, edit, write, todo",
    "autoloadSkills: [legion-retro, legion-fast-feedback]",
    "color: cyan",
    "---",
    "",
    "The body, kept as it is: read, glob.",
    "",
  ].join("\n");
  expect(roleAgent("claude", "worker.md", source, skill)).toBe(
    [
      "---",
      "name: worker",
      "description: |",
      "  Two lines",
      "  of description.",
      "tools: Read, Bash, Edit, Write",
      "skills: [legion-retro, legion-fast-feedback]",
      "color: cyan",
      "---",
      "",
      "The body, kept as it is: read, glob.",
      "",
    ].join("\n")
  );
  expect(roleAgent("omp", "worker.md", source, skill)).toBe(source);
});

test("an agent that lists a skill which only a person may start holds the skill's text instead", () => {
  const source =
    "---\nname: auditor\nautoloadSkills: [deep-audit, legion-retro]\n---\nApply `skill://deep-audit`.\n";
  for (const [host, field] of [
    ["claude", "skills"],
    ["omp", "autoloadSkills"],
  ] as const) {
    expect(roleAgent(host, "auditor.md", source, skill), host).toBe(
      `---\nname: auditor\n${field}: [legion-retro]\n---\nApply \`skill://deep-audit\`.\n` +
        "\n---\n\nThis is `skill://deep-audit`, whole:\n\n# The rubric\n"
    );
    const only = source.replace(", legion-retro", "");
    expect(roleAgent(host, "auditor.md", only, skill), host).not.toContain(`${field}:`);
  }
});

// If this test fails because it is brittle, delete it.
test("an agent naming a tool with no Claude Code mapping, or keeping none, is refused", () => {
  const claude = (file: string, source: string) => () => roleAgent("claude", file, source, skill);
  expect(claude("a.md", "---\nname: a\ntools: read, lsp\n---\n")).toThrow(
    "a.md lists the tool lsp, which CLAUDE_TOOL_NAMES does not map"
  );
  expect(claude("b.md", "---\nname: b\ntools: glob, grep\n---\n")).toThrow(
    "b.md keeps no tool Claude Code has"
  );
  expect(claude("c.md", "no frontmatter\n")).toThrow("c.md has no frontmatter");
});

test("every role has every agent on each host, and its two thermonuclear reviewers hold their rubric", () => {
  const files = readdirSync(AGENTS).sort();
  const reviewers = ["thermonuclear-code-quality", "thermonuclear-deep-review"];
  expect(readdirSync(out).sort()).toEqual(ROLES);
  for (const role of ROLES) {
    expect(readdirSync(join(out, role)).sort(), role).toEqual([...AGENT_HOSTS].sort());
    for (const host of AGENT_HOSTS) {
      const built = join(out, role, host, "agents");
      expect(readdirSync(built).sort(), `${role}/${host}`).toEqual(files);
      for (const file of files) {
        const text = readFileSync(join(built, file), "utf8");
        const name = file.slice(0, -".md".length);
        expect(text, `${host}/${file}`).not.toMatch(/^(skills|autoloadSkills):.*thermonuclear/m);
        if (!reviewers.includes(name)) {
          expect(text, `${host}/${file}`).not.toContain("This is `skill://");
          continue;
        }
        const source = readFileSync(join(REPO_ROOT, "skills", name, "SKILL.md"), "utf8");
        const rubric = source.slice(source.indexOf("\n---\n") + "\n---\n".length);
        expect(rubric, name).toStartWith("\n# ");
        expect(
          text.endsWith(`This is \`skill://${name}\`, whole:\n${rubric}`),
          `${role}/${host}/${name}`
        ).toBe(true);
      }
    }
  }
});
