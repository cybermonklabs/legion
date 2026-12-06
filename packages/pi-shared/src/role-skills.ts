/**
 * The skills each Legion role sees: the table in `role-skills.json`, the one place that says it,
 * read and checked once as the module loads.
 *
 * A row names skills by source. `legion` is a skill of the repository's `skills/` that
 * `@sjawhar/pi-legion` ships. Each community package is a skill of that package's `skills/`, at
 * the release `@sjawhar/pi-legion` pins in its `dependencies` and bundles, and claude-envoy pins
 * in its `devDependencies`. Each harness gives a role its row and nothing more from these
 * sources:
 *
 * - Oh My Pi: pi-legion's `resources_discover` hook gives the session one directory of links, one
 *   for each skill of its row (`packages/pi-legion/src/role-skills.ts`). pi-legion declares no
 *   skill directory in its manifest's `omp.skills`, and runs no community package's extension.
 * - Claude Code: claude-envoy's build writes, for each row, one plugin for each source
 *   (`roles/<row>/<source>/`), named for its source so a community skill's calls of its siblings
 *   (`superpowers:writing-plans`) resolve.
 *
 * Every skill a session finds from another source (pi-envoy's, the repository's, the
 * deployment's) stays visible beside its row.
 */

import { LEGION_ROLES } from "@legion/contracts/legion-roles";
import legacySkills from "./legacy-skills.json" with { type: "json" };
import table from "./role-skills.json" with { type: "json" };

/** Main's complete Legion catalog, selected when a project names no rebuilt profile. */
export const LEGACY_LEGION_SKILLS: readonly string[] = legacySkills;

/** Both catalogs ship, but a session discovers only its selected catalog. */
export function shippedLegionSkills(): readonly string[] {
  return SHIPPED_LEGION;
}

/** The community packages Legion pins and bundles, each the name of its npm package. */
export const COMMUNITY_PACKAGES = ["superpowers", "compound-engineering"] as const;
export type CommunityPackage = (typeof COMMUNITY_PACKAGES)[number];

/** Where a row's skill comes from: Legion's own skills, then each community package. */
export const SKILL_SOURCES = ["legion", ...COMMUNITY_PACKAGES] as const;
export type SkillSource = (typeof SKILL_SOURCES)[number];

/** The rows: each of Legion's six roles, and the controller. A retro runs in the implementer's
 *  claim, and a sub-architect in the architect's, so each takes that row. */
export const ROLE_SKILL_ROWS = [...LEGION_ROLES, "controller"] as const;
export type RoleSkillRow = (typeof ROLE_SKILL_ROWS)[number];

/** One row: each source's skills, sorted, each named once. */
export type RoleSkills = { readonly [S in SkillSource]: readonly string[] };

/** A skill's name: its directory's name in its source, never a path. */
const SKILL_NAME = /^[a-z0-9](?:[a-z0-9._-]*[a-z0-9])?$/;

/** The table `raw` as rows, or an error naming the first thing it holds that is not a row of
 *  `ROLE_SKILL_ROWS` with a sorted list of skill names for each of `SKILL_SOURCES`. The key `//`
 *  is the table's comment. */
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

const SHIPPED_LEGION: readonly string[] = Object.freeze(
  [...new Set([...LEGACY_LEGION_SKILLS, ...EVERY_ROW.legion])].sort()
);

/** The skills of `row`. */
export function roleSkills(row: RoleSkillRow): RoleSkills {
  return ROWS[row];
}

/** Every rebuilt row's skills, by source. shippedLegionSkills adds the legacy catalog for
 *  packaging and the boot probe. Under legacy, an ordinary session gets the legacy catalog; under
 *  rebuilt, every row's Legion skills. */
export function everyRowSkills(): RoleSkills {
  return EVERY_ROW;
}
