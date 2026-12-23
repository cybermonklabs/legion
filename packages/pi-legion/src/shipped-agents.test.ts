import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";

const agentsDir = join(import.meta.dir, "..");
const agents = readdirSync(join(agentsDir, "agents"))
  .filter((name) => name.endsWith(".md"))
  .map((name) => join("agents", name));

function definition(file: string): { fields: Record<string, unknown>; body: string } {
  const text = readFileSync(join(agentsDir, file), "utf8");
  const frontmatter = /^---\n([\s\S]*?)\n---\n/.exec(text);
  if (!frontmatter) throw new Error(`${file} has no frontmatter`);
  return {
    fields: Bun.YAML.parse(frontmatter[1]) as Record<string, unknown>,
    body: text.slice(frontmatter[0].length),
  };
}

function toolsOf(fields: Record<string, unknown>): string[] {
  return String(fields.tools)
    .split(",")
    .map((tool) => tool.trim());
}

test.each(agents)("%s declares the name of its file", (file) => {
  expect(definition(file).fields.name).toBe(basename(file).replace(/\.md$/, ""));
});

test.each(agents)("%s declares its model only as role aliases", (file) => {
  const { model } = definition(file).fields;
  expect(model === undefined || typeof model === "string" || Array.isArray(model)).toBe(true);
  const entries = model === undefined ? [] : Array.isArray(model) ? model : [model];
  for (const entry of entries) {
    expect(typeof entry).toBe("string");
    for (const selector of String(entry)
      .split(",")
      .map((part) => part.trim())
      .filter(Boolean)) {
      expect(selector).toMatch(/^@[a-z]/);
    }
  }
});

test.each(agents)("%s autoloads exactly the skill:// names its body already has", (file) => {
  const { fields, body } = definition(file);
  const autoload = fields.autoloadSkills;
  const entries =
    autoload === undefined ? [] : Array.isArray(autoload) ? autoload : String(autoload).split(",");
  const autoloaded = new Set(entries.map((name) => String(name).trim()).filter(Boolean));
  const named = new Set(
    [...body.matchAll(/skill:\/\/([a-z0-9](?:[a-z0-9._-]*[a-z0-9])?)/g)].map(([, name]) => name)
  );
  expect([...autoloaded].sort(), `${file}'s autoloadSkills vs its skill:// names`).toEqual(
    [...named].sort()
  );
});

test.each(agents)("%s declares no blocking field", (file) => {
  expect(definition(file).fields, `${file}'s frontmatter`).not.toHaveProperty("blocking");
});

test.each([
  ["agents/spec-reviewer.md", "@oracle"],
  ["agents/plan-reviewer.md", "@review"],
  ["agents/goal-red-team.md", "@review"],
])("%s checks on %s and edits no file, with bash among its tools", (file, model) => {
  const { fields } = definition(file);
  expect(fields.model).toEqual([model]);
  const allowed: Record<string, true> = {
    read: true,
    glob: true,
    grep: true,
    find: true,
    lsp: true,
    ast_grep: true,
    todo: true,
    bash: true,
  };
  const tools = toolsOf(fields);
  expect(
    tools.filter((tool) => allowed[tool] !== true),
    `${file} lists a mutation tool`
  ).toEqual([]);
  expect(tools).toContain("bash");
});

test("agents/fresh-reader.md reads on @review with file tools alone", () => {
  const { fields } = definition("agents/fresh-reader.md");
  expect(fields.model).toEqual(["@review"]);
  expect(toolsOf(fields)).toEqual(["read", "glob", "grep"]);
});
