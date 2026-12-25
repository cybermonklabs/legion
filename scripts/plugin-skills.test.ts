import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readdirSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { PLUGINS, PluginSkillsError, pluginSkills } from "./plugin-skills";

const SCRIPT = join(import.meta.dir, "plugin-skills.ts");
const SKILLS = resolve(import.meta.dir, "..", "skills");
const DISPATCH_SKILLS = [
  "asking-well",
  "dispatch-decision-support",
  "dispatch-first",
  "dispatch-writing-specs",
  "spec-statement-review",
  "using-dispatch",
];

const scratch: string[] = [];
afterEach(() => {
  for (const directory of scratch.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function skillsRoot(skills: Record<string, string>): string {
  const root = realpathSync(mkdtempSync(join(tmpdir(), "plugin-skills-")));
  scratch.push(root);
  for (const [name, text] of Object.entries(skills)) {
    mkdirSync(join(root, name));
    writeFileSync(join(root, name, "SKILL.md"), text);
  }
  return root;
}

function skill(name: string, extra = ""): string {
  return `---\nname: ${name}\ndescription: "Use when testing."\n${extra}---\n\n# ${name}\n`;
}

const member = (name: string, plugins: string) => skill(name, `metadata:\n  plugins: ${plugins}\n`);

function refusal(root: string, plugin = "pi-dispatch"): string {
  try {
    pluginSkills(root, plugin);
  } catch (error) {
    expect(error).toBeInstanceOf(PluginSkillsError);
    return (error as Error).message;
  }
  throw new Error(`pluginSkills(${root}, ${plugin}) refused nothing`);
}

test("the skills whose front matter names the plugin, sorted, and no other", () => {
  const root = skillsRoot({
    zeta: member("zeta", "pi-dispatch claude-envoy"),
    alpha: member("alpha", "pi-envoy pi-dispatch"),
    envoy: member("envoy", "pi-envoy"),
    plain: skill("plain"),
    other: skill("other", "metadata:\n  owner: someone\n"),
  });
  mkdirSync(join(root, "no-skill-file"));
  writeFileSync(join(root, "AGENTS.md"), "# Skills\n");
  expect(pluginSkills(root, "pi-dispatch")).toEqual(["alpha", "zeta"]);
  expect(pluginSkills(root, "pi-envoy")).toEqual(["alpha", "envoy"]);
  expect(pluginSkills(root, "claude-envoy")).toEqual(["zeta"]);
  expect(pluginSkills(root, "pi-legion")).toEqual([]);
});

test("a name is matched whole, so a plugin whose name another contains is no member", () => {
  const root = skillsRoot({ a: member("a", "pi-dispatch") });
  expect(pluginSkills(root, "pi-dispatch")).toEqual(["a"]);
  expect(pluginSkills(root, "codex-envoy")).toEqual([]);
});

test("the repository's six Dispatch skills name every plugin that ships them", () => {
  for (const plugin of ["pi-dispatch", "pi-envoy", "claude-envoy", "codex-envoy"]) {
    expect({ plugin, skills: pluginSkills(SKILLS, plugin) }).toEqual({
      plugin,
      skills: DISPATCH_SKILLS,
    });
  }
  expect(pluginSkills(SKILLS, "pi-legion")).toEqual([]);
});

test("refuses a SKILL.md with no front matter, naming the file", () => {
  const root = skillsRoot({ ok: member("ok", "pi-dispatch"), bare: "# bare\n\nno front matter\n" });
  expect(refusal(root)).toBe(
    `${join(root, "bare", "SKILL.md")} has no front matter: it must open with a line "---" and close it with another`
  );
});

test("refuses front matter that does not parse, naming the file", () => {
  const root = skillsRoot({ broken: skill("broken", "metadata: [pi-dispatch\n") });
  expect(refusal(root)).toStartWith(
    `${join(root, "broken", "SKILL.md")}'s front matter does not parse as YAML: `
  );
});

test("refuses front matter that is not a map, naming the file", () => {
  const root = skillsRoot({ list: "---\n- pi-dispatch\n---\n" });
  expect(refusal(root)).toBe(`${join(root, "list", "SKILL.md")}'s front matter is not a map`);
});

test("refuses metadata that is not a map, naming the file", () => {
  const root = skillsRoot({ flat: skill("flat", "metadata: pi-dispatch\n") });
  expect(refusal(root)).toBe(`${join(root, "flat", "SKILL.md")}'s metadata is not a map`);
});

test("refuses metadata.plugins that is not a string, naming the file", () => {
  const root = skillsRoot({ listed: skill("listed", "metadata:\n  plugins: [pi-dispatch]\n") });
  expect(refusal(root)).toStartWith(
    `${join(root, "listed", "SKILL.md")}'s metadata.plugins is not a string;`
  );
});

test("refuses a plugin name that is not one of the five, naming the file and the name", () => {
  const root = skillsRoot({ typo: member("typo", "pi-dispatch pi-dispach") });
  expect(refusal(root)).toStartWith(
    `${join(root, "typo", "SKILL.md")}'s metadata.plugins names "pi-dispach", which is not one of ${PLUGINS.join(", ")}`
  );
});

test("refuses names separated by anything but single spaces", () => {
  for (const plugins of ["pi-dispatch  pi-envoy", "pi-dispatch,pi-envoy", '"pi-dispatch "']) {
    const root = skillsRoot({ spaced: member("spaced", plugins) });
    expect(refusal(root)).toContain(
      `${join(root, "spaced", "SKILL.md")}'s metadata.plugins names `
    );
  }
});

test("a refusal in a skill that does not name the plugin still refuses the plugin's list", () => {
  const root = skillsRoot({
    ok: member("ok", "pi-dispatch"),
    other: skill("other", "metadata: none\n"),
  });
  expect(refusal(root, "pi-dispatch")).toBe(
    `${join(root, "other", "SKILL.md")}'s metadata is not a map`
  );
});

test("refuses a plugin that is not one of the five", () => {
  const root = skillsRoot({ ok: member("ok", "pi-dispatch") });
  for (const plugin of ["@sjawhar/pi-dispatch", "pi-shared", ""]) {
    expect(refusal(root, plugin)).toBe(
      `${JSON.stringify(plugin)} is not a plugin a skill can name; name one of ${PLUGINS.join(", ")}`
    );
  }
});

test("the command prints the repository's skills of the plugin, one a line", () => {
  const run = Bun.spawnSync([process.execPath, SCRIPT, "pi-dispatch"], { stderr: "pipe" });
  expect({ exit: run.exitCode, stderr: run.stderr.toString() }).toEqual({ exit: 0, stderr: "" });
  expect(run.stdout.toString()).toBe(DISPATCH_SKILLS.map((name) => `${name}\n`).join(""));
  expect(readdirSync(SKILLS)).toEqual(expect.arrayContaining(DISPATCH_SKILLS));
});

test("the command refuses an argument that is not one of the five, and a wrong count", () => {
  const unknown = Bun.spawnSync([process.execPath, SCRIPT, "@sjawhar/pi-dispatch"], {
    stderr: "pipe",
  });
  expect({ exit: unknown.exitCode, stdout: unknown.stdout.toString() }).toEqual({
    exit: 1,
    stdout: "",
  });
  expect(unknown.stderr.toString()).toStartWith(
    'plugin-skills: "@sjawhar/pi-dispatch" is not a plugin a skill can name'
  );
  const none = Bun.spawnSync([process.execPath, SCRIPT], { stderr: "pipe" });
  expect(none.exitCode).toBe(2);
  expect(none.stderr.toString()).toStartWith("usage: bun scripts/plugin-skills.ts <");
});
