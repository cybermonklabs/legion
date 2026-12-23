import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { COMMUNITY_PACKAGES, everyRowSkills } from "../src/role-skills";
import { REPO_ROOT } from "./skills-guard";

function manifest(dir: string): Record<string, unknown> {
  return JSON.parse(readFileSync(path.join(REPO_ROOT, "packages", dir, "package.json"), "utf8"));
}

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

function tarballRefusal(name: string, spec: string): string | undefined {
  const match = /^file:(?:[A-Za-z0-9._-]+\/)*([A-Za-z0-9._-]+?)-([0-9a-f]{40})\.tgz$/.exec(spec);
  if (match === null) return `${spec} names no tarball named by a whole commit`;
  if (match[1] !== name) return `${spec} names a tarball of ${match[1]}, not of ${name}`;
  return undefined;
}

function tarballOf(dir: string, spec: string): string {
  return path.resolve(REPO_ROOT, "packages", dir, spec.slice("file:".length));
}

test("pi-legion installs each community package from a committed tarball and bundles it, and depends on nothing else", () => {
  const pkg = manifest("pi-legion");
  const dependencies = specs(pkg, "dependencies");
  expect(Object.keys(dependencies).sort()).toEqual([...COMMUNITY_PACKAGES].sort());
  const tarballs = COMMUNITY_PACKAGES.map((name) => {
    const spec = dependencies[name] ?? "";
    expect(tarballRefusal(name, spec), name).toBeUndefined();
    return path.relative(REPO_ROOT, tarballOf("pi-legion", spec));
  });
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

// If this test fails because it is brittle, delete it.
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
