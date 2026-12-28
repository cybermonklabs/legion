/**
 * Generate role skill files and role text for each host program, independent of any plugin.
 *
 * Usage:
 *   bun scripts/generate-role-files.ts --role <role> --host <omp|claude|codex> --out <dir>
 *   bun scripts/generate-role-files.ts --all --out <dir>
 *   bun scripts/generate-role-files.ts --list <role>
 *
 * The output directory receives:
 *   <out>/<host>/skills/<role>/<skill-name>/SKILL.md   — each skill of the role's row
 *   <out>/<host>/roles/<role>.md                       — the role text
 *
 * When --host is "codex", explicit-only skills also get an agents/openai.yaml.
 * When --host is "claude" or "omp", disable-model-invocation is kept in frontmatter.
 *
 * The script reads the same sources as pi-legion's SkillCollections and claude-envoy's build:
 *   - packages/pi-shared/src/role-skills.json
 *   - skills/<name>/SKILL.md                (Legion skills)
 *   - node_modules/<source>/skills/<name>/  (community skills, when installed)
 *   - .legion/roles/<role>.md               (role text)
 *
 * Community skill roots default to node_modules/<source>/skills/ under the repo root.
 * Override with --community-root <source>=<path> for each source.
 */

import { cpSync, existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import {
  applyCodexTransform,
  CODEX_EXPLICIT_SKILLS,
  enforcePolicyYaml,
  hasDisableModelInvocation,
  parseEffectivePolicy,
  stripDisableModelInvocation,
} from "./codex-skill-transform";

// ---------------------------------------------------------------------------
// Constants
// ---------------------------------------------------------------------------

export type Host = "omp" | "claude" | "codex";

export type SkillSourceKey = "legion" | "superpowers" | "compound-engineering";
export const SKILL_SOURCE_KEYS: readonly SkillSourceKey[] = [
  "legion",
  "superpowers",
  "compound-engineering",
] as const;

export interface RoleSkills {
  readonly legion: readonly string[];
  readonly superpowers: readonly string[];
  readonly "compound-engineering": readonly string[];
}

// Re-export shared transform types for test consumers
export {
  applyCodexTransform,
  CODEX_EXPLICIT_SKILLS,
  enforcePolicyYaml,
  hasDisableModelInvocation,
  parseEffectivePolicy,
  stripDisableModelInvocation,
};
// Alias for backward compatibility with existing callers
export const stripModelInvocationLine = stripDisableModelInvocation;

/** Skills whose releases keep disable-model-invocation for a person's command,
 *  but Legion's prompts load them, so the role's copy strips that line. */
const MODEL_INVOKED: Partial<Record<SkillSourceKey, readonly string[]>> = {
  "compound-engineering": ["ce-dogfood"],
};

// ---------------------------------------------------------------------------
// Skill table
// ---------------------------------------------------------------------------

export function readSkillTable(repoRoot: string): Record<string, RoleSkills> {
  const path = join(repoRoot, "packages", "pi-shared", "src", "role-skills.json");
  const raw = JSON.parse(readFileSync(path, "utf8"));
  const rows: Record<string, RoleSkills> = {};
  for (const [key, value] of Object.entries(raw)) {
    if (key === "//") continue;
    rows[key] = value as RoleSkills;
  }
  return rows;
}

// ---------------------------------------------------------------------------
// Skill resolution
// ---------------------------------------------------------------------------

export interface SkillRoots {
  /** Path to the repo's skills/ directory (for "legion" source). */
  readonly legion: string;
  /** Path to each community package's skills/ directory. */
  readonly community: Readonly<Record<string, string>>;
}

function resolveSkillDir(roots: SkillRoots, source: SkillSourceKey, name: string): string {
  const root = source === "legion" ? roots.legion : roots.community[source];
  if (!root) {
    throw new Error(`no skill root for "${source}"; provide --community-root ${source}=<path>`);
  }
  const dir = join(root, name);
  const file = join(dir, "SKILL.md");
  if (!existsSync(file)) {
    throw new Error(`${source} skill "${name}" is not at ${file}; the role skill table names it`);
  }
  return dir;
}

// ---------------------------------------------------------------------------
// Generation
// ---------------------------------------------------------------------------

export interface GenerateOptions {
  readonly role: string;
  readonly host: Host;
  readonly outDir: string;
  readonly repoRoot: string;
  readonly skillRoots: SkillRoots;
}

export interface GenerateResult {
  readonly skills: string[];
  readonly roleTextPath: string | null;
}

export function generateRoleFiles(options: GenerateOptions): GenerateResult {
  const { role, host, outDir, repoRoot, skillRoots } = options;
  const table = readSkillTable(repoRoot);
  const row = table[role];
  if (!row) {
    throw new Error(
      `role "${role}" not found in role-skills.json; available: ${Object.keys(table).join(", ")}`
    );
  }

  const skillsDir = join(outDir, host, "skills", role);
  mkdirSync(skillsDir, { recursive: true });

  // Collect and check for duplicates
  const seen = new Set<string>();
  const skillNames: string[] = [];

  for (const source of SKILL_SOURCE_KEYS) {
    for (const name of row[source]) {
      if (seen.has(name)) {
        throw new Error(`skill "${name}" appears in more than one source for role "${role}"`);
      }
      seen.add(name);

      const sourceDir = resolveSkillDir(skillRoots, source, name);
      const destDir = join(skillsDir, name);
      cpSync(sourceDir, destDir, { recursive: true, dereference: true });

      const skillFile = join(destDir, "SKILL.md");
      let text = readFileSync(skillFile, "utf8");

      // MODEL_INVOKED skills: strip disable-model-invocation so the role can invoke them
      const modelInvoked = source !== "legion" && (MODEL_INVOKED[source]?.includes(name) ?? false);
      if (modelInvoked) {
        text = stripModelInvocationLine(skillFile, text, true);
        writeFileSync(skillFile, text);
      }

      // Codex: explicit-only skills need an agents/openai.yaml and the frontmatter line stripped.
      // Uses the shared transform from codex-skill-transform.ts — same code path as the
      // shell installer in the Docker image.
      if (host === "codex") {
        applyCodexTransform(destDir);
      }

      skillNames.push(name);
    }
  }

  // Write role text
  let roleTextPath: string | null = null;
  const roleFile = join(repoRoot, ".legion", "roles", `${role}.md`);
  if (existsSync(roleFile)) {
    const rolesOutDir = join(outDir, host, "roles");
    mkdirSync(rolesOutDir, { recursive: true });
    const dest = join(rolesOutDir, `${role}.md`);
    cpSync(roleFile, dest);
    roleTextPath = dest;
  }

  return { skills: skillNames, roleTextPath };
}

/** List the short names of skills in a generated role directory. */
export function listGeneratedSkills(outDir: string, host: Host, role: string): string[] {
  const dir = join(outDir, host, "skills", role);
  if (!existsSync(dir)) return [];
  return readdirSync(dir)
    .filter((name) => existsSync(join(dir, name, "SKILL.md")))
    .sort();
}

// ---------------------------------------------------------------------------
// CLI
// ---------------------------------------------------------------------------

function usage(): never {
  process.stderr.write(
    "usage:\n" +
      "  bun scripts/generate-role-files.ts --role <role> --host <omp|claude|codex> --out <dir> [--community-root <source>=<path>]\n" +
      "  bun scripts/generate-role-files.ts --all --out <dir> [--community-root <source>=<path>]\n" +
      "  bun scripts/generate-role-files.ts --list <role>\n"
  );
  process.exit(2);
}

if (import.meta.main) {
  const repoRoot = resolve(import.meta.dir, "..");
  const args = process.argv.slice(2);
  let all = false;
  let role: string | undefined;
  let host: Host | undefined;
  let outDir: string | undefined;
  let listRole: string | undefined;
  const communityRoots: Record<string, string> = {};

  for (let i = 0; i < args.length; i++) {
    const arg = args[i] as string;
    switch (arg) {
      case "--all":
        all = true;
        break;
      case "--role":
        role = args[++i];
        break;
      case "--host":
        host = args[++i] as Host;
        break;
      case "--out":
        outDir = args[++i];
        break;
      case "--list":
        listRole = args[++i];
        break;
      case "--community-root": {
        const value = args[++i] as string;
        const eq = value.indexOf("=");
        if (eq < 0) {
          process.stderr.write(`--community-root value must be source=path, got: ${value}\n`);
          process.exit(2);
        }
        communityRoots[value.slice(0, eq)] = resolve(value.slice(eq + 1));
        break;
      }
      default:
        usage();
    }
  }

  if (listRole !== undefined) {
    const table = readSkillTable(repoRoot);
    const row = table[listRole];
    if (!row) {
      process.stderr.write(`role "${listRole}" not found\n`);
      process.exit(1);
    }
    for (const source of SKILL_SOURCE_KEYS) {
      for (const name of row[source]) {
        process.stdout.write(`${name}\n`);
      }
    }
    process.exit(0);
  }

  if (!outDir) usage();

  const skillRoots: SkillRoots = {
    legion: join(repoRoot, "skills"),
    community: {
      superpowers:
        communityRoots.superpowers ?? join(repoRoot, "node_modules", "superpowers", "skills"),
      "compound-engineering":
        communityRoots["compound-engineering"] ??
        join(repoRoot, "node_modules", "compound-engineering", "skills"),
    },
  };

  const hosts: Host[] = ["omp", "claude", "codex"];

  if (all) {
    const table = readSkillTable(repoRoot);
    for (const r of Object.keys(table)) {
      for (const h of hosts) {
        generateRoleFiles({ role: r, host: h, outDir, repoRoot, skillRoots });
      }
    }
    console.log("Generated role files for all roles and hosts");
  } else {
    if (!role || !host) usage();
    const result = generateRoleFiles({ role, host, outDir, repoRoot, skillRoots });
    console.log(`Generated ${result.skills.length} skills for ${role}/${host}`);
    if (result.roleTextPath) console.log(`Role text: ${result.roleTextPath}`);
  }
}
