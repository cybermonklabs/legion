import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT } from "./skills-guard";

// The community packages Legion ships (`../src/role-skills.ts`): each pinned to one release in
// @sjawhar/pi-legion's `dependencies`, which it bundles, and claude-envoy's `devDependencies`,
// from which its build copies each role's skills; each pin resolved to one commit in bun.lock; and
// no file of a package copied into a tree Legion packages text from (`PACKAGED_TEXT`).

/**
 * Every tree of this repository a Legion artifact takes skill, agent or prompt text from: the
 * skills both Oh My Pi plugins stage and claude-envoy's build copies (`skills/`; the entries of
 * `packages/claude-envoy/skills/` are links into it, so it holds no text of its own), each
 * package's own `agents/` and each of its profiles' `agents/` (the task agents pi-legion ships and
 * claude-envoy converts, `packages/pi-legion/profiles/rebuilt/agents/` among them), and the role
 * prompts the daemon embeds (the Markdown of its prompts tree). A copy of a community package's
 * text anywhere else ships in no artifact. The CI gate of this package's tests names the same
 * trees, so a change anywhere else selects no run of it.
 */
const PACKAGED_TEXT = [
  "skills",
  ":(glob)packages/*/agents/**",
  ":(glob)packages/*/profiles/*/agents/**",
  ":(glob)packages/daemon/internal/prompts/**/*.md",
];

/** The manifest of the workspace package in `packages/<dir>`. */
function manifest(dir: string): Record<string, unknown> {
  return JSON.parse(readFileSync(path.join(REPO_ROOT, "packages", dir, "package.json"), "utf8"));
}

/** A manifest field that maps names to specs, or an empty record when the field is absent. */
function specs(record: Record<string, unknown>, field: string): Record<string, string> {
  const value = record[field];
  if (value === undefined) return {};
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`${field} is not an object`);
  }
  return Object.fromEntries(
    Object.entries(value).map(([name, spec]) => [name, typeof spec === "string" ? spec : ""])
  );
}

/**
 * Why `spec` pins no release, or undefined when it does: a GitHub repository at a release tag (a
 * tag holding a version, `v7.0.2` or `compound-engineering-v3.39.0`) or at a whole commit. A range,
 * a branch and a repository with no ref name no one release.
 */
function pinRefusal(spec: string): string | undefined {
  const match = /^github:[A-Za-z0-9._-]+\/[A-Za-z0-9._-]+#(.+)$/.exec(spec);
  if (match === null) return `${spec} names no GitHub repository at a ref`;
  const ref = match[1] ?? "";
  if (/^[0-9a-f]{40}$/.test(ref)) return undefined;
  if (/^(?:[A-Za-z0-9._-]*-)?v?\d+\.\d+\.\d+$/.test(ref)) return undefined;
  return `${spec} names the ref ${ref}, which is neither a release tag nor a whole commit`;
}

test("the pin check refuses a range, a branch and a repository with no ref", () => {
  expect(pinRefusal("github:obra/superpowers#v7.0.2")).toBeUndefined();
  expect(
    pinRefusal("github:EveryInc/compound-engineering-plugin#compound-engineering-v3.39.0")
  ).toBeUndefined();
  expect(pinRefusal(`github:obra/superpowers#${"a".repeat(40)}`)).toBeUndefined();
  expect(pinRefusal("^7.0.2")).toContain("names no GitHub repository");
  expect(pinRefusal("github:obra/superpowers")).toContain("names no GitHub repository");
  expect(pinRefusal("github:obra/superpowers#main")).toContain("neither a release tag");
  expect(pinRefusal("github:obra/superpowers#semver:^7.0.0")).toContain("neither a release tag");
});

test("pi-legion pins each community package at a release and bundles it, and depends on nothing else", () => {
  const pkg = manifest("pi-legion");
  const dependencies = specs(pkg, "dependencies");
  expect(Object.keys(dependencies).sort()).toEqual([...COMMUNITY_PACKAGES].sort());
  for (const name of COMMUNITY_PACKAGES) {
    expect(pinRefusal(dependencies[name] ?? ""), name).toBeUndefined();
  }
  expect(pkg.bundledDependencies).toEqual([...COMMUNITY_PACKAGES]);
});

test("claude-envoy pins each community package at pi-legion's release", () => {
  const legion = specs(manifest("pi-legion"), "dependencies");
  const claude = specs(manifest("claude-envoy"), "devDependencies");
  for (const name of COMMUNITY_PACKAGES) {
    expect(claude[name], name).toBe(legion[name]);
  }
  expect(specs(manifest("claude-envoy"), "dependencies")).toEqual({});
});

test("bun.lock resolves each pin to one commit", () => {
  const lock = readFileSync(path.join(REPO_ROOT, "bun.lock"), "utf8");
  for (const name of COMMUNITY_PACKAGES) {
    const repository = /^github:([^#]+)#/.exec(
      specs(manifest("pi-legion"), "dependencies")[name] ?? ""
    );
    const resolved = new RegExp(
      `^\\s*"${name}": \\["${name}@github:${repository?.[1] ?? "?"}#([0-9a-f]{7,40})"`,
      "m"
    ).exec(lock);
    expect(resolved?.[1], `${name} in bun.lock`).toMatch(/^[0-9a-f]{7,40}$/);
  }
});

test("every skill a row names is in the package each plugin installs", () => {
  const every = everyRowSkills();
  for (const plugin of ["pi-legion", "claude-envoy"]) {
    for (const name of COMMUNITY_PACKAGES) {
      const skills = path.join(REPO_ROOT, "packages", plugin, "node_modules", name, "skills");
      const missing = every[name].filter(
        (skill) => !existsSync(path.join(skills, skill, "SKILL.md"))
      );
      expect(missing, `${plugin}'s ${name}`).toEqual([]);
    }
  }
});

/** The `SKILL.md` and agent definitions a package ships: every `SKILL.md` under its `skills/`,
 *  and every Markdown file under its `agents/`. */
function shippedTexts(root: string): string[] {
  const found: string[] = [];
  for (const [dir, keep] of [
    ["skills", (file: string) => path.basename(file) === "SKILL.md"],
    ["agents", (file: string) => file.endsWith(".md")],
  ] as const) {
    const base = path.join(root, dir);
    if (!existsSync(base)) continue;
    for (const entry of readdirSync(base, { recursive: true, encoding: "utf8" })) {
      const file = path.join(base, entry);
      if (keep(file) && statSync(file).isFile()) found.push(file);
    }
  }
  return found;
}

test("no SKILL.md or agent definition of a community package is a file Legion packages", () => {
  // Each shipped text by its size and then its digest: a tracked file is read only when its size
  // is one of theirs.
  const shipped = new Map<number, Map<string, string>>();
  const sha256 = (file: string) => createHash("sha256").update(readFileSync(file)).digest("hex");
  for (const name of COMMUNITY_PACKAGES) {
    const root = path.join(REPO_ROOT, "packages", "pi-legion", "node_modules", name);
    for (const file of shippedTexts(root)) {
      const size = statSync(file).size;
      const bySize = shipped.get(size) ?? new Map<string, string>();
      bySize.set(sha256(file), `${name}/${path.relative(root, file)}`);
      shipped.set(size, bySize);
    }
  }
  // Not vacuous: the packages ship texts to look for, and each packaged tree has files to look in.
  expect([...shipped.values()].reduce((count, bySize) => count + bySize.size, 0)).toBeGreaterThan(
    20
  );
  const listed = Bun.spawnSync(["git", "ls-files", "-z", "--", ...PACKAGED_TEXT], {
    cwd: REPO_ROOT,
  });
  expect(listed.exitCode).toBe(0);
  const tracked = listed.stdout.toString().split("\0").filter(Boolean);
  for (const root of [
    "skills/",
    "packages/pi-legion/agents/",
    "packages/pi-legion/profiles/rebuilt/agents/",
    "packages/daemon/internal/prompts/",
  ]) {
    expect(
      tracked.some((file) => file.startsWith(root)),
      root
    ).toBe(true);
  }
  const copies = tracked.flatMap((file) => {
    const full = path.join(REPO_ROOT, file);
    const stat = existsSync(full) ? statSync(full) : undefined;
    const bySize = stat?.isFile() ? shipped.get(stat.size) : undefined;
    const copied = bySize?.get(sha256(full));
    return copied === undefined ? [] : [`${file} is ${copied}`];
  });
  expect(copies).toEqual([]);
});
