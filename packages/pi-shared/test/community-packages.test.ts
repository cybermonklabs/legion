import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import path from "node:path";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT } from "./skills-guard";

// The community packages Legion ships (`../src/role-skills.ts`): each installed from a tarball
// committed beside @sjawhar/pi-legion's manifest and named by the commit it was packed from
// (packages/pi-legion/README.md, "The community packages"), in that package's `dependencies`, which
// it bundles, and in claude-envoy's `devDependencies`, from which its build copies each role's
// skills; bun.lock holding each tarball's own digest, so a frozen install fetches neither from
// GitHub; and no file of a package copied into a tree Legion packages text from (`PACKAGED_TEXT`).

/**
 * Every tree of this repository a Legion artifact takes skill, agent or prompt text from: the
 * skills both Oh My Pi plugins stage and claude-envoy's build copies (`skills/`; the entries of
 * `packages/claude-envoy/skills/` are links into it, so it holds no text of its own), each
 * package's own `agents/` (the task agents pi-legion ships and claude-envoy converts), and the role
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
 * Why `spec` names no committed tarball of the community package `name`, or undefined when it
 * does: a `file:` path to `<name>-<whole commit>.tgz`. A GitHub repository, a range and a tarball
 * named by no whole commit name nothing that the checkout holds at one commit.
 */
function tarballRefusal(name: string, spec: string): string | undefined {
  const match = /^file:(?:[A-Za-z0-9._-]+\/)*([A-Za-z0-9._-]+?)-([0-9a-f]{40})\.tgz$/.exec(spec);
  if (match === null) return `${spec} names no tarball named by a whole commit`;
  if (match[1] !== name) return `${spec} names a tarball of ${match[1]}, not of ${name}`;
  return undefined;
}

/** The file a `file:` spec of the workspace package in `packages/<dir>` names. */
function tarballOf(dir: string, spec: string): string {
  return path.resolve(REPO_ROOT, "packages", dir, spec.slice("file:".length));
}

test("the tarball check refuses a GitHub pin, a range, a short commit and another package's tarball", () => {
  const commit = "a".repeat(40);
  expect(tarballRefusal("superpowers", `file:./superpowers-${commit}.tgz`)).toBeUndefined();
  expect(
    tarballRefusal("compound-engineering", `file:../pi-legion/compound-engineering-${commit}.tgz`)
  ).toBeUndefined();
  expect(tarballRefusal("superpowers", "github:obra/superpowers#v7.0.2")).toContain(
    "names no tarball"
  );
  expect(tarballRefusal("superpowers", "^7.0.2")).toContain("names no tarball");
  expect(tarballRefusal("superpowers", "file:./superpowers-22f0b463.tgz")).toContain(
    "names no tarball"
  );
  expect(tarballRefusal("superpowers", `file:./compound-engineering-${commit}.tgz`)).toContain(
    "not of superpowers"
  );
});

test("pi-legion installs each community package from a committed tarball and bundles it, and depends on nothing else", () => {
  const pkg = manifest("pi-legion");
  const dependencies = specs(pkg, "dependencies");
  expect(Object.keys(dependencies).sort()).toEqual([...COMMUNITY_PACKAGES].sort());
  const tarballs = COMMUNITY_PACKAGES.map((name) => {
    const spec = dependencies[name] ?? "";
    expect(tarballRefusal(name, spec), name).toBeUndefined();
    return path.relative(REPO_ROOT, tarballOf("pi-legion", spec));
  });
  // Committed, not only present: the root .gitignore ignores every *.tgz it names no exception for.
  const tracked = Bun.spawnSync(["git", "ls-files", "--error-unmatch", "--", ...tarballs], {
    cwd: REPO_ROOT,
  });
  expect(tracked.exitCode, tracked.stderr.toString()).toBe(0);
  expect(pkg.bundledDependencies).toEqual([...COMMUNITY_PACKAGES]);
});

test("claude-envoy installs each community package from pi-legion's tarball", () => {
  const legion = specs(manifest("pi-legion"), "dependencies");
  const claude = specs(manifest("claude-envoy"), "devDependencies");
  for (const name of COMMUNITY_PACKAGES) {
    expect(tarballOf("claude-envoy", claude[name] ?? "file:"), name).toBe(
      tarballOf("pi-legion", legion[name] ?? "file:")
    );
  }
  expect(specs(manifest("claude-envoy"), "dependencies")).toEqual({});
});

test("bun.lock holds the digest of each committed tarball", () => {
  const lock = readFileSync(path.join(REPO_ROOT, "bun.lock"), "utf8");
  for (const name of COMMUNITY_PACKAGES) {
    const file = tarballOf("pi-legion", specs(manifest("pi-legion"), "dependencies")[name] ?? "");
    const digest = `sha512-${createHash("sha512").update(readFileSync(file)).digest("base64")}`;
    // Each workspace that installs the package has its entry, with the path from that workspace.
    const entries = [
      ...lock.matchAll(
        new RegExp(`^\\s*"(?:[^"]+/)?${name}": \\["${name}@([^"]+)",.*"(sha512-[^"]+)"\\],?$`, "gm")
      ),
    ];
    expect(entries.length, `${name}'s entries in bun.lock`).toBeGreaterThan(0);
    for (const [, resolved, integrity] of entries) {
      expect(path.basename(resolved ?? ""), name).toBe(path.basename(file));
      expect(integrity, name).toBe(digest);
    }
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
