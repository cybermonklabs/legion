import { LEGION_ROLES } from "@legion/contracts/legion-roles";
import table from "./role-skills.json" with { type: "json" };

export const COMMUNITY_PACKAGES = ["superpowers", "compound-engineering"] as const;
export type CommunityPackage = (typeof COMMUNITY_PACKAGES)[number];

export const SKILL_SOURCES = ["legion", ...COMMUNITY_PACKAGES] as const;
export type SkillSource = (typeof SKILL_SOURCES)[number];

export const ROLE_SKILL_ROWS = [...LEGION_ROLES, "controller"] as const;
export type RoleSkillRow = (typeof ROLE_SKILL_ROWS)[number];

export type RoleSkills = { readonly [S in SkillSource]: readonly string[] };

const SKILL_NAME = /^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$/;

export function parseRoleSkills(raw: unknown): Readonly<Record<RoleSkillRow, RoleSkills>> {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error("the role skill table is not an object of rows");
  }
  const entries = Object.entries(raw).filter(([key]) => key !== "//");
  for (const [key] of entries) {
    if (!ROLE_SKILL_ROWS.some((row) => row === key)) {
      throw new Error(
        `the role skill table's row "${key}" is not a role; the rows are ${ROLE_SKILL_ROWS.join(", ")}`
      );
    }
  }
  const rows = new Map(entries);
  const parsed = {} as Record<RoleSkillRow, RoleSkills>;
  for (const row of ROLE_SKILL_ROWS) {
    if (!rows.has(row)) throw new Error(`the role skill table has no row "${row}"`);
    parsed[row] = parseRow(row, rows.get(row));
  }
  return parsed;
}

function parseRow(row: RoleSkillRow, raw: unknown): RoleSkills {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error(`the role skill table's row "${row}" is not an object of sources`);
  }
  for (const key of Object.keys(raw)) {
    if (!SKILL_SOURCES.some((source) => source === key)) {
      throw new Error(
        `the role skill table's row "${row}" names the source "${key}"; the sources are ${SKILL_SOURCES.join(", ")}`
      );
    }
  }
  const sources = new Map(Object.entries(raw));
  const parsed = {} as Record<SkillSource, readonly string[]>;
  for (const source of SKILL_SOURCES) {
    const skills = sources.get(source);
    if (!Array.isArray(skills)) {
      throw new Error(`the role skill table's row "${row}" has no "${source}" list`);
    }
    for (const skill of skills) {
      if (typeof skill !== "string" || !SKILL_NAME.test(skill)) {
        throw new Error(
          `the role skill table's row "${row}" names the ${source} skill ${JSON.stringify(skill)}, which is no skill directory's name`
        );
      }
    }
    const sorted = [...new Set<string>(skills)].sort();
    if (sorted.length !== skills.length || sorted.some((skill, i) => skill !== skills[i])) {
      throw new Error(
        `the role skill table's row "${row}" lists its ${source} skills out of order or twice`
      );
    }
    parsed[source] = Object.freeze(sorted);
  }
  return Object.freeze(parsed);
}

const ROWS = parseRoleSkills(table);

const EVERY_ROW: RoleSkills = (() => {
  const every = {} as Record<SkillSource, readonly string[]>;
  for (const source of SKILL_SOURCES) {
    every[source] = Object.freeze(
      [...new Set(ROLE_SKILL_ROWS.flatMap((row) => ROWS[row][source]))].sort()
    );
  }
  return Object.freeze(every);
})();

export function roleSkills(row: RoleSkillRow): RoleSkills {
  return ROWS[row];
}

export function everyRowSkills(): RoleSkills {
  return EVERY_ROW;
}

const MODEL_INVOKED: Partial<Record<CommunityPackage, readonly string[]>> = {
  "compound-engineering": ["ce-dogfood"],
};

const MODEL_INVOCATION_OFF = "disable-model-invocation: true\n";

export function modelInvoked(source: SkillSource, name: string): boolean {
  return source !== "legion" && (MODEL_INVOKED[source]?.includes(name) ?? false);
}

export function allowModelInvocation(file: string, text: string): string {
  const end = text.startsWith("---\n") ? text.indexOf("\n---\n", 3) : -1;
  const at = end < 0 ? -1 : text.slice(0, end + 1).indexOf(`\n${MODEL_INVOCATION_OFF}`);
  if (at < 0) {
    throw new Error(
      `${file}'s frontmatter holds no "${MODEL_INVOCATION_OFF.trim()}" line, and MODEL_INVOKED names its skill`
    );
  }
  return text.slice(0, at + 1) + text.slice(at + 1 + MODEL_INVOCATION_OFF.length);
}
