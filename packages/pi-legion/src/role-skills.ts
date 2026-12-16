/**
 * The skills Oh My Pi gives a session from this plugin: its row of the role skill table
 * (`@legion/pi-shared/role-skills`), as one directory that the extension's `resources_discover`
 * hook returns.
 *
 * Oh My Pi scans a directory a hook returns for the skill directories below it, and never reads
 * a `SKILL.md` of that directory itself, so a skill directory returned alone would give nothing,
 * and a package's whole `skills/` would give every skill it holds. So the collection is a private
 * directory holding one entry for each skill of the row, each a link to that skill's whole
 * directory: Legion's own in the skills this plugin ships, and a community package's in the
 * release this plugin bundles under its own `node_modules/`. Oh My Pi leaves a skill whose
 * frontmatter says `disable-model-invocation: true` out of the list the model is shown, so a skill
 * the shared policy lets a role's model invoke (`modelInvoked`) is instead a directory of the
 * collection's own: its `SKILL.md` is the release's without that line (`allowModelInvocation`),
 * and each other entry is a link to the release's. Nothing of a package is imported, run or
 * changed, and no package is registered as a plugin, so neither its extension nor its start text
 * reaches the session. A hook adds directories and removes none, so every skill the session finds
 * from another source stays.
 */
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { isLegionRole } from "@legion/contracts";
import {
  allowModelInvocation,
  COMMUNITY_PACKAGES,
  everyRowSkills,
  modelInvoked,
  type RoleSkillRow,
  type RoleSkills,
  roleSkills,
  SKILL_SOURCES,
  type SkillSource,
} from "@legion/pi-shared/role-skills";
import type { LegionSessionKind } from "./classify";

/** The row a session takes, and the key its collection is kept under. */
export interface SessionSkills {
  readonly key: string;
  readonly skills: RoleSkills;
}

/** A row of `legion`'s skills and an empty list for each community package. */
function legionOnly(legion: readonly string[]): RoleSkills {
  const none = Object.fromEntries(COMMUNITY_PACKAGES.map((source) => [source, []]));
  return { legion, ...none } as RoleSkills;
}

/**
 * The row a role of the deployment or of a plan takes by the type of its step: the row of Legion's
 * role of that type. The design type and a deployment's own types have none.
 */
const STEP_TYPE_ROWS: Readonly<Record<string, RoleSkillRow>> = {
  planning: "planner",
  implementation: "implementer",
  testing: "tester",
  review: "reviewer",
};

/**
 * Sessions get their role's row: the controller's in either launch form, the architect's for
 * either architect, and each phase worker's own role's. A role that is none of Legion's gets the
 * row of its step's type (`STEP_TYPE_ROWS`); with no such row, it gets the generic step's Legion
 * skills and no community row. Other sessions get Legion skills only.
 */
export function sessionSkills(kind: LegionSessionKind): SessionSkills {
  switch (kind.kind) {
    case "controller":
      return { key: "controller", skills: roleSkills("controller") };
    case "root-architect":
      return { key: "architect", skills: roleSkills("architect") };
    case "phase-worker": {
      if (isLegionRole(kind.role)) return { key: kind.role, skills: roleSkills(kind.role) };
      const typed =
        kind.type !== undefined && Object.hasOwn(STEP_TYPE_ROWS, kind.type)
          ? STEP_TYPE_ROWS[kind.type]
          : undefined;
      if (typed !== undefined) return { key: typed, skills: roleSkills(typed) };
      // A role with no row of its type has no community row. Match Claude's generic step plugin.
      return { key: "deployment", skills: legionOnly(roleSkills("implementer").legion) };
    }
    case "not-legion":
      return { key: "session", skills: legionOnly(everyRowSkills().legion) };
  }
}

/**
 * Where this plugin's own skills are, under its root: `dist/skills`, which the prepack stages and
 * the tarball ships; or, in a checkout, where nothing is staged, the repository's `skills/`, two
 * directories above the package, which the prepack stages from.
 */
export function legionSkillsRoot(pluginRoot: string): string {
  const staged = path.join(pluginRoot, "dist", "skills");
  return existsSync(staged) ? staged : path.resolve(pluginRoot, "..", "..", "skills");
}

/** One skill of a row and the directory it is in. */
export interface SkillDirectory {
  readonly name: string;
  readonly source: SkillSource;
  readonly dir: string;
}

/**
 * The directory of each skill of `skills`, by source in `SKILL_SOURCES`' order: a Legion skill's
 * under `legionSkillsRoot`, a package's under `node_modules/<package>/skills` of `pluginRoot`, the
 * copy this plugin bundles and never one another plugin or the deployment installed. A skill
 * whose `SKILL.md` is not there is refused, naming it and the path.
 */
export function skillDirectories(pluginRoot: string, skills: RoleSkills): SkillDirectory[] {
  const found: SkillDirectory[] = [];
  for (const source of SKILL_SOURCES) {
    const root =
      source === "legion"
        ? legionSkillsRoot(pluginRoot)
        : path.join(pluginRoot, "node_modules", source, "skills");
    for (const name of skills[source]) {
      const dir = path.join(root, name);
      const file = path.join(dir, "SKILL.md");
      if (!existsSync(file)) {
        throw new Error(
          `${source} skill "${name}" is not at ${file}; the role skill table names it, and this plugin must ship it`
        );
      }
      found.push({ name, source, dir });
    }
  }
  return found;
}

/**
 * Each row's collection for one process: one private directory made below `parent` (the system's
 * temporary directory) the first time a collection is asked for, and in it one directory per key,
 * made once and given again to every session and `task` subagent of the process that asks for it.
 * `dispose` removes them all; the extension calls it as the process exits.
 */
export class SkillCollections {
  readonly #pluginRoot: string;
  readonly #parent: string;
  #root: string | undefined;
  readonly #made = new Map<string, string>();

  constructor(pluginRoot: string, parent: string = tmpdir()) {
    this.#pluginRoot = pluginRoot;
    this.#parent = parent;
  }

  /** The collection of `skills` under `key`: a directory whose entries are exactly the row's
   *  skills, each a link to its directory (`skillDirectories`), or, for a skill `modelInvoked`
   *  names, a directory holding its `SKILL.md` without the `disable-model-invocation` line and a
   *  link to each other entry of its directory. */
  collection(key: string, skills: RoleSkills): string {
    const made = this.#made.get(key);
    if (made !== undefined) return made;
    const sources = new Map<string, SkillSource>();
    for (const source of SKILL_SOURCES) {
      for (const name of skills[source]) {
        const first = sources.get(name);
        if (first !== undefined) {
          throw new Error(
            `the row "${key}" names the skill "${name}" twice, from ${first} and from ${source}`
          );
        }
        sources.set(name, source);
      }
    }
    const directories = skillDirectories(this.#pluginRoot, skills);
    // Each SKILL.md the policy changes, changed before anything is made, so a release that no
    // longer marks one is refused with no collection half made.
    const invoked = new Map<string, string>();
    for (const { name, source, dir } of directories) {
      if (!modelInvoked(source, name)) continue;
      const file = path.join(dir, "SKILL.md");
      invoked.set(name, allowModelInvocation(file, readFileSync(file, "utf8")));
    }
    if (this.#root === undefined) {
      mkdirSync(this.#parent, { recursive: true });
      this.#root = mkdtempSync(path.join(this.#parent, "legion-role-skills-"));
    }
    const collection = path.join(this.#root, key);
    mkdirSync(collection);
    for (const { name, dir } of directories) {
      const entry = path.join(collection, name);
      const text = invoked.get(name);
      if (text === undefined) {
        symlinkSync(dir, entry, "dir");
        continue;
      }
      mkdirSync(entry);
      writeFileSync(path.join(entry, "SKILL.md"), text);
      for (const child of readdirSync(dir)) {
        if (child !== "SKILL.md") symlinkSync(path.join(dir, child), path.join(entry, child));
      }
    }
    this.#made.set(key, collection);
    return collection;
  }

  /** Removes every collection made, and none of the files or directories the links name. */
  dispose(): void {
    if (this.#root !== undefined) rmSync(this.#root, { recursive: true, force: true });
    this.#root = undefined;
    this.#made.clear();
  }
}
