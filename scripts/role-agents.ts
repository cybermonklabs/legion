import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { hasDisableModelInvocation } from "./codex-skill-transform";

const REPO_ROOT = resolve(import.meta.dir, "..");

export const AGENT_HOSTS = ["omp", "claude"] as const;
export type AgentHost = (typeof AGENT_HOSTS)[number];

export const CLAUDE_TOOL_NAMES: Readonly<Record<string, string | null>> = {
  read: "Read",
  bash: "Bash",
  edit: "Edit",
  write: "Write",
  web_search: "WebSearch",
  glob: null,
  grep: null,
  todo: null,
};

const FRONT_MATTER = /^---\n([\s\S]*?)\n---\n/;

function claudeTools(file: string, value: string): string {
  const tools = value.split(",").flatMap((entry) => {
    const tool = entry.trim();
    const mapped = CLAUDE_TOOL_NAMES[tool];
    if (mapped === undefined) {
      throw new Error(`${file} lists the tool ${tool}, which CLAUDE_TOOL_NAMES does not map`);
    }
    return mapped === null ? [] : [mapped];
  });
  if (tools.length === 0) throw new Error(`${file} keeps no tool Claude Code has`);
  return `tools: ${tools.join(", ")}`;
}

// autoloaded splits the skills that an agent loads at its start. No role is given a skill that only a person
// may start, so the agent's own text gets the whole of such a skill.
function autoloaded(
  file: string,
  value: string,
  skill: (name: string) => string
): { readonly names: readonly string[]; readonly texts: string } {
  const list = /^\[(.*)\]$/.exec(value)?.[1];
  if (list === undefined) throw new Error(`${file}'s autoloadSkills is not a flow list`);
  const names: string[] = [];
  let texts = "";
  for (const entry of list.split(",")) {
    const name = entry.trim();
    const source = skill(name);
    const front = FRONT_MATTER.exec(source);
    if (front === null) throw new Error(`skill ${name} has no frontmatter`);
    if (hasDisableModelInvocation(source)) {
      texts += `\n---\n\nThis is \`skill://${name}\`, whole:\n${source.slice(front[0].length)}`;
    } else {
      names.push(name);
    }
  }
  return { names, texts };
}

export function roleAgent(
  host: AgentHost,
  file: string,
  source: string,
  skill: (name: string) => string
): string {
  const match = FRONT_MATTER.exec(source);
  if (match === null) throw new Error(`${file} has no frontmatter`);
  const claude = host === "claude";
  const lines: string[] = [];
  let appended = "";
  let dropping = false;
  for (const line of (match[1] as string).split("\n")) {
    if (claude && line.startsWith("#")) continue;
    const key = /^([A-Za-z]+):/.exec(line)?.[1];
    if (key === undefined) {
      if (!dropping) lines.push(line);
      continue;
    }
    const value = line.slice(key.length + 1).trim();
    dropping = claude && key === "model";
    if (dropping) continue;
    if (key === "autoloadSkills") {
      const { names, texts } = autoloaded(file, value, skill);
      appended = texts;
      if (names.length > 0) lines.push(`${claude ? "skills" : key}: [${names.join(", ")}]`);
    } else {
      lines.push(claude && key === "tools" ? claudeTools(file, value) : line);
    }
  }
  return `---\n${lines.join("\n")}\n---\n${source.slice(match[0].length)}${appended}`;
}

export function writeRoleAgents(outDir: string): void {
  const table = JSON.parse(
    readFileSync(join(REPO_ROOT, "packages", "pi-shared", "src", "role-skills.json"), "utf8")
  ) as Record<string, unknown>;
  const roles = Object.keys(table).filter((key) => key !== "//");
  const agents = join(REPO_ROOT, "packages", "pi-legion", "agents");
  const skill = (name: string) => readFileSync(join(REPO_ROOT, "skills", name, "SKILL.md"), "utf8");
  for (const file of readdirSync(agents).filter((name) => name.endsWith(".md"))) {
    const source = readFileSync(join(agents, file), "utf8");
    for (const host of AGENT_HOSTS) {
      const text = roleAgent(host, file, source, skill);
      for (const role of roles) {
        const into = join(outDir, role, host, "agents");
        mkdirSync(into, { recursive: true });
        writeFileSync(join(into, file), text);
      }
    }
  }
}

if (import.meta.main) {
  const [flag, outDir, ...rest] = process.argv.slice(2);
  if (flag !== "--out" || outDir === undefined || rest.length > 0) {
    process.stderr.write("usage: bun scripts/role-agents.ts --out <dir>\n");
    process.exit(2);
  }
  writeRoleAgents(resolve(outDir));
}
