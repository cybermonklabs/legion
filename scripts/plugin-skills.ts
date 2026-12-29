import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";

export const PLUGINS = [
  "pi-envoy",
  "pi-dispatch",
  "pi-legion",
  "pi-cipher",
  "claude-envoy",
  "claude-code-dispatch",
  "claude-code-cipher",
  "codex-envoy",
  "codex-dispatch",
  "codex-cipher",
] as const;

export type Plugin = (typeof PLUGINS)[number];

export class PluginSkillsError extends Error {
  override readonly name = "PluginSkillsError";
}

const FRONT_MATTER = /^---\r?\n([\s\S]*?)\r?\n---\r?\n/;

function isPlugin(name: string): name is Plugin {
  return (PLUGINS as readonly string[]).includes(name);
}

function isMap(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function pluginsOf(file: string): string[] {
  const frontMatter = FRONT_MATTER.exec(readFileSync(file, "utf8"))?.[1];
  if (frontMatter === undefined) {
    throw new PluginSkillsError(
      `${file} has no front matter: it must open with a line "---" and close it with another`
    );
  }
  let parsed: unknown;
  try {
    parsed = Bun.YAML.parse(frontMatter);
  } catch (error) {
    throw new PluginSkillsError(
      `${file}'s front matter does not parse as YAML: ${(error as Error).message}`
    );
  }
  if (!isMap(parsed)) throw new PluginSkillsError(`${file}'s front matter is not a map`);
  if (!("metadata" in parsed)) return [];
  const { metadata } = parsed;
  if (!isMap(metadata)) throw new PluginSkillsError(`${file}'s metadata is not a map`);
  if (!("plugins" in metadata)) return [];
  const { plugins } = metadata;
  if (typeof plugins !== "string") {
    throw new PluginSkillsError(
      `${file}'s metadata.plugins is not a string; write the plugin names on one line, separated by single spaces`
    );
  }
  const names = plugins.split(" ");
  const unknown = names.filter((name) => !isPlugin(name));
  if (unknown.length > 0) {
    throw new PluginSkillsError(
      `${file}'s metadata.plugins names ${unknown.map((name) => JSON.stringify(name)).join(", ")}, which is not one of ${PLUGINS.join(", ")}; separate the names by single spaces`
    );
  }
  return names;
}

export function pluginSkills(skillsRoot: string, plugin: string): string[] {
  if (!isPlugin(plugin)) {
    throw new PluginSkillsError(
      `${JSON.stringify(plugin)} is not a plugin a skill can name; name one of ${PLUGINS.join(", ")}`
    );
  }
  const members: string[] = [];
  for (const name of readdirSync(skillsRoot).sort()) {
    const file = join(skillsRoot, name, "SKILL.md");
    if (!statSync(join(skillsRoot, name)).isDirectory() || !existsSync(file)) continue;
    if (pluginsOf(file).includes(plugin)) members.push(name);
  }
  return members;
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  if (args.length !== 1) {
    process.stderr.write(`usage: bun scripts/plugin-skills.ts <${PLUGINS.join("|")}>\n`);
    process.exit(2);
  }
  try {
    const skills = pluginSkills(resolve(import.meta.dir, "..", "skills"), args[0] as string);
    process.stdout.write(skills.map((skill) => `${skill}\n`).join(""));
  } catch (error) {
    if (!(error instanceof PluginSkillsError)) throw error;
    process.stderr.write(`plugin-skills: ${error.message}\n`);
    process.exit(1);
  }
}
