import { expect, test } from "bun:test";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readlinkSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import {
  COMMUNITY_PACKAGES,
  everyRowSkills,
  LEGACY_LEGION_SKILLS,
  ROLE_SKILL_ROWS,
  roleSkills,
} from "@legion/pi-shared/role-skills";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { legionSkillsRoot, SkillCollections, sessionSkills, skillDirectories } from "./role-skills";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const work = temporaryDirectory("pi-legion-role-skills");

test("each kind of session takes its role's row, and a session that is no role takes Legion's own skills alone", () => {
  expect(sessionSkills({ kind: "controller" }, "rebuilt")).toEqual({
    key: "controller",
    skills: roleSkills("controller"),
  });
  expect(sessionSkills({ kind: "root-architect", tree: "ACME-1" }, "rebuilt")).toEqual({
    key: "architect",
    skills: roleSkills("architect"),
  });
  // A sub-architect is a phase worker on the architect role.
  expect(
    sessionSkills(
      { kind: "phase-worker", role: "architect", tree: "ACME-1", issue: "ACME-2" },
      "rebuilt"
    )
  ).toEqual({ key: "architect", skills: roleSkills("architect") });
  expect(
    sessionSkills(
      { kind: "phase-worker", role: "tester", tree: "ACME-1", issue: "ACME-1" },
      "rebuilt"
    )
  ).toEqual({ key: "tester", skills: roleSkills("tester") });
  const plain = sessionSkills({ kind: "not-legion" }, "rebuilt");
  expect(plain.key).toBe("session");
  expect(plain.skills.legion).toEqual(everyRowSkills().legion);
  for (const pkg of COMMUNITY_PACKAGES) expect(plain.skills[pkg]).toEqual([]);
});

test("legacy skill collections remain complete and separate across profile switches", () => {
  const collections = new SkillCollections(PACKAGE_ROOT, path.join(work, "profiles"));
  const kind = { kind: "phase-worker", role: "tester", tree: "ACME-1", issue: "ACME-1" } as const;
  try {
    const legacy = sessionSkills(kind, "legacy");
    const oldPath = collections.collection(legacy.key, legacy.skills);
    const rebuilt = sessionSkills(kind, "rebuilt");
    const newPath = collections.collection(rebuilt.key, rebuilt.skills);
    expect(oldPath).not.toBe(newPath);
    expect(readdirSync(oldPath).sort()).toEqual([...LEGACY_LEGION_SKILLS]);
    expect(readdirSync(newPath).sort()).toEqual(Object.values(roleSkills("tester")).flat().sort());
    expect(collections.collection(sessionSkills(kind, "legacy").key, legacy.skills)).toBe(oldPath);
    for (const source of COMMUNITY_PACKAGES) expect(legacy.skills[source]).toEqual([]);
  } finally {
    collections.dispose();
  }
});

test("in a checkout, Legion's skills come from the repository's skills/ and each package's from its installed release", () => {
  expect(legionSkillsRoot(PACKAGE_ROOT)).toBe(path.join(REPO_ROOT, "skills"));
  const found = skillDirectories(PACKAGE_ROOT, everyRowSkills());
  // Not vacuous: one directory for each skill some row names.
  const named = Object.values(everyRowSkills()).flat();
  expect(found.map(({ name }) => name).sort()).toEqual([...named].sort());
  for (const { name, source, dir } of found) {
    expect(existsSync(path.join(dir, "SKILL.md"))).toBe(true);
    expect(dir).toBe(
      source === "legion"
        ? path.join(REPO_ROOT, "skills", name)
        : path.join(PACKAGE_ROOT, "node_modules", source, "skills", name)
    );
  }
});

test("a packed plugin's Legion skills are the ones its prepack staged into dist/skills", () => {
  const root = path.join(work, "packed");
  mkdirSync(path.join(root, "dist", "skills"), { recursive: true });
  expect(legionSkillsRoot(root)).toBe(path.join(root, "dist", "skills"));
});

test("a skill of a row its plugin does not hold is refused, naming the skill and where it looked", () => {
  const root = path.join(work, "missing");
  mkdirSync(path.join(root, "dist", "skills", "legion-worker"), { recursive: true });
  writeFileSync(path.join(root, "dist", "skills", "legion-worker", "SKILL.md"), "---\n---\n");
  const row = {
    legion: ["legion-worker"],
    superpowers: ["brainstorming"],
    "compound-engineering": [],
  };
  expect(() => skillDirectories(root, row)).toThrow(
    `superpowers skill "brainstorming" is not at ${path.join(root, "node_modules", "superpowers", "skills", "brainstorming", "SKILL.md")}`
  );
});

test("each row's collection holds one link for each skill of the row, to the whole installed directory", () => {
  const collections = new SkillCollections(PACKAGE_ROOT, path.join(work, "collections"));
  try {
    for (const row of ROLE_SKILL_ROWS) {
      const skills = roleSkills(row);
      const collection = collections.collection(row, skills);
      const named = Object.values(skills).flat().sort();
      expect(readdirSync(collection).sort()).toEqual(named);
      for (const { name, dir } of skillDirectories(PACKAGE_ROOT, skills)) {
        const link = path.join(collection, name);
        expect(lstatSync(link).isSymbolicLink()).toBe(true);
        expect(readlinkSync(link)).toBe(dir);
      }
    }
    // The tester's collection reaches the whole of ce-dogfood's directory, the references its
    // SKILL.md reads included, and holds no brainstorming.
    const tester = collections.collection("tester", roleSkills("tester"));
    expect(existsSync(path.join(tester, "ce-dogfood", "references", "phases.md"))).toBe(true);
    expect(existsSync(path.join(tester, "brainstorming"))).toBe(false);
    // Asked again, a collection is the one already made.
    expect(collections.collection("tester", roleSkills("tester"))).toBe(tester);
  } finally {
    collections.dispose();
  }
});

test("disposing removes every collection, and the links' targets stay", () => {
  const parent = path.join(work, "disposed");
  const collections = new SkillCollections(PACKAGE_ROOT, parent);
  const collection = collections.collection("merger", roleSkills("merger"));
  const target = realpathSync(path.join(collection, "verification-before-completion"));
  collections.dispose();
  expect(existsSync(collection)).toBe(false);
  expect(existsSync(path.join(target, "SKILL.md"))).toBe(true);
});

test("two sources naming one skill in a row are refused, since one directory can hold one link of a name", () => {
  const collections = new SkillCollections(PACKAGE_ROOT, path.join(work, "clash"));
  try {
    const row = {
      legion: ["legion-worker"],
      superpowers: ["legion-worker"],
      "compound-engineering": [],
    };
    expect(() => collections.collection("clash", row)).toThrow(
      'the row "clash" names the skill "legion-worker" twice, from legion and from superpowers'
    );
  } finally {
    collections.dispose();
  }
});
