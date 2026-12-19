import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import {
  COMMUNITY_PACKAGES,
  everyRowSkills,
  type RoleSkills,
  roleSkills,
} from "@legion/pi-shared/role-skills";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { legionSkillsRoot, SkillCollections, sessionSkills, skillDirectories } from "./role-skills";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const work = temporaryDirectory("pi-legion-role-skills");

/** compound-engineering's ce-dogfood as this plugin bundles it: a skill of the tester's row whose
 *  release keeps it for a person's command. */
const DOGFOOD = path.join(
  PACKAGE_ROOT,
  "node_modules",
  "compound-engineering",
  "skills",
  "ce-dogfood"
);

test("each kind of session takes its role's row, and a session that is no role takes Legion's own skills alone", () => {
  expect(sessionSkills({ kind: "controller" })).toEqual({
    key: "controller",
    skills: roleSkills("controller"),
  });
  expect(sessionSkills({ kind: "root-architect", tree: "ACME-1" })).toEqual({
    key: "architect",
    skills: roleSkills("architect"),
  });
  // A sub-architect is a phase worker on the architect role.
  expect(
    sessionSkills({ kind: "phase-worker", role: "architect", tree: "ACME-1", issue: "ACME-2" })
  ).toEqual({ key: "architect", skills: roleSkills("architect") });
  expect(
    sessionSkills({ kind: "phase-worker", role: "tester", tree: "ACME-1", issue: "ACME-1" })
  ).toEqual({ key: "tester", skills: roleSkills("tester") });
  const plain = sessionSkills({ kind: "not-legion" });
  expect(plain.key).toBe("session");
  expect(plain.skills.legion).toEqual(everyRowSkills().legion);
  for (const pkg of COMMUNITY_PACKAGES) expect(plain.skills[pkg]).toEqual([]);
});

// A role of the deployment or of a plan is told the type of its step (LEGION_ROLE_TYPE), and takes
// the row of Legion's role of that type, so a prompt written for that type of work can load the
// skills it names. The architect's `brainstorming` is in none of those rows.
test("a role of the deployment or of a plan takes the row of its step's type; one of a type with no row takes Legion's generic step skills alone", () => {
  const worker = { kind: "phase-worker", role: "prober", tree: "ACME-1", issue: "ACME-2" } as const;
  for (const [type, row] of [
    ["planning", "planner"],
    ["implementation", "implementer"],
    ["testing", "tester"],
    ["review", "reviewer"],
  ] as const) {
    const selected = sessionSkills({ ...worker, type });
    expect(selected).toEqual({ key: row, skills: roleSkills(row) });
    expect(selected.skills.superpowers).not.toContain("brainstorming");
  }
  for (const type of [undefined, "design", "security", "constructor"]) {
    const selected = sessionSkills(type === undefined ? worker : { ...worker, type });
    expect(selected.key).toBe("deployment");
    expect(selected.skills.legion).toEqual(roleSkills("implementer").legion);
    for (const pkg of COMMUNITY_PACKAGES) expect(selected.skills[pkg]).toEqual([]);
  }
});

test("a role's skill collection always contains its rebuilt row and is reused", () => {
  const collections = new SkillCollections(PACKAGE_ROOT, path.join(work, "roles"));
  const kind = { kind: "phase-worker", role: "tester", tree: "ACME-1", issue: "ACME-1" } as const;
  try {
    const selected = sessionSkills(kind);
    const collection = collections.collection(selected.key, selected.skills);
    expect(readdirSync(collection).sort()).toEqual(
      Object.values(roleSkills("tester")).flat().sort()
    );
    expect(collections.collection(selected.key, selected.skills)).toBe(collection);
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
  mkdirSync(path.join(root, "dist", "skills", "legion-fast-feedback"), { recursive: true });
  writeFileSync(
    path.join(root, "dist", "skills", "legion-fast-feedback", "SKILL.md"),
    "---\n---\n"
  );
  const row = {
    legion: ["legion-fast-feedback"],
    superpowers: ["brainstorming"],
    "compound-engineering": [],
  };
  expect(() => skillDirectories(root, row)).toThrow(
    `superpowers skill "brainstorming" is not at ${path.join(root, "node_modules", "superpowers", "skills", "brainstorming", "SKILL.md")}`
  );
});

test("a same-named skill from another source keeps model invocation disabled", () => {
  const root = path.join(work, "provider");
  const legion = path.join(root, "dist", "skills", "ce-dogfood");
  const superpowers = path.join(root, "node_modules", "superpowers", "skills", "ce-dogfood");
  for (const dir of [legion, superpowers]) {
    mkdirSync(dir, { recursive: true });
    writeFileSync(
      path.join(dir, "SKILL.md"),
      "---\nname: ce-dogfood\ndisable-model-invocation: true\n---\n"
    );
  }
  const none = { legion: [], superpowers: [], "compound-engineering": [] };
  const rows: [string, RoleSkills][] = [
    ["legion", { ...none, legion: ["ce-dogfood"] }],
    ["superpowers", { ...none, superpowers: ["ce-dogfood"] }],
  ];
  const collections = new SkillCollections(root, path.join(work, "provider-collections"));
  try {
    for (const [key, row] of rows) {
      const entry = path.join(collections.collection(key, row), "ce-dogfood");
      expect(readFileSync(path.join(entry, "SKILL.md"), "utf8"), key).toContain(
        "\ndisable-model-invocation: true\n"
      );
    }
  } finally {
    collections.dispose();
  }
});

test("a release whose skill the model may invoke holds no disable-model-invocation line is refused at each ask, naming its SKILL.md", () => {
  const root = path.join(work, "unmarked");
  const dir = path.join(root, "node_modules", "compound-engineering", "skills", "ce-dogfood");
  mkdirSync(dir, { recursive: true });
  writeFileSync(path.join(dir, "SKILL.md"), "---\nname: ce-dogfood\n---\n");
  const collections = new SkillCollections(root, path.join(work, "unmarked-collections"));
  try {
    const row = { legion: [], superpowers: [], "compound-engineering": ["ce-dogfood"] };
    // The second ask is refused for the same reason: the first made nothing half-way.
    for (const ask of ["first", "second"]) {
      expect(() => collections.collection("tester", row), ask).toThrow(path.join(dir, "SKILL.md"));
    }
  } finally {
    collections.dispose();
  }
});

test("disposing removes every collection, its views among them, and leaves each directory and file they reach as it was", () => {
  const parent = path.join(work, "disposed");
  const release = readFileSync(path.join(DOGFOOD, "SKILL.md"), "utf8");
  const collections = new SkillCollections(PACKAGE_ROOT, parent);
  const merger = collections.collection("merger", roleSkills("merger"));
  const target = realpathSync(path.join(merger, "verification-before-completion"));
  const tester = collections.collection("tester", roleSkills("tester"));
  collections.dispose();
  expect(existsSync(merger)).toBe(false);
  expect(existsSync(tester)).toBe(false);
  expect(existsSync(path.join(target, "SKILL.md"))).toBe(true);
  expect(readFileSync(path.join(DOGFOOD, "SKILL.md"), "utf8")).toBe(release);
  expect(existsSync(path.join(DOGFOOD, "references", "phases.md"))).toBe(true);
});

test("two sources naming one skill in a row are refused, since one directory can hold one link of a name", () => {
  const collections = new SkillCollections(PACKAGE_ROOT, path.join(work, "clash"));
  try {
    const row = {
      legion: ["legion-fast-feedback"],
      superpowers: ["legion-fast-feedback"],
      "compound-engineering": [],
    };
    expect(() => collections.collection("clash", row)).toThrow(
      'the row "clash" names the skill "legion-fast-feedback" twice, from legion and from superpowers'
    );
  } finally {
    collections.dispose();
  }
});
