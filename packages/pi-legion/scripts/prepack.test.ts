import { describe, expect, test } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import * as path from "node:path";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SkillCollections, sessionSkills } from "../src/role-skills";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const PACK_SCRIPT = "scripts/e2e/lib/pack-plugin.sh";

describe("the e2e pack (scripts/e2e/lib/pack-plugin.sh)", () => {
  const work = temporaryDirectory("pi-legion-pack", { real: true });
  test("packs from a copy and the installed artifact supplies role skills, the API contract and preload", () => {
    const file = path.join(PACKAGE_ROOT, "package.json");
    const before = { bytes: readFileSync(file, "utf8"), ctime: statSync(file).ctimeMs };
    const out = path.join(work, "out");
    const pack = Bun.spawnSync(["bash", path.join(REPO_ROOT, PACK_SCRIPT), "pi-legion", out], {
      stderr: "pipe",
    });
    expect({
      exit: pack.exitCode,
      stderr: pack.exitCode === 0 ? "" : pack.stderr.toString(),
    }).toEqual({ exit: 0, stderr: "" });
    const tarball = pack.stdout.toString().trim();
    const unpacked = path.join(work, "unpacked");
    mkdirSync(unpacked);
    const unpack = Bun.spawnSync(["tar", "xzf", tarball, "-C", unpacked], { stderr: "pipe" });
    expect(unpack.exitCode, unpack.stderr.toString()).toBe(0);
    const plugin = path.join(unpacked, "package");
    const packed: PluginManifest & { omp?: { skills?: string[] } } = JSON.parse(
      readFileSync(path.join(plugin, "package.json"), "utf8")
    );
    expect(packed.legion?.daemonApiVersion).toBe(
      daemonContract(JSON.parse(before.bytes) as PluginManifest, import.meta.dir)
    );
    expect(packed.omp?.skills ?? []).toEqual([]);
    for (const member of [
      "preload/not-dumpable.ts",
      "agents/spec-reviewer.md",
      "agents/deep-worker.md",
    ]) {
      expect(statSync(path.join(plugin, member)).isFile()).toBe(true);
    }
    const collections = new SkillCollections(plugin, work);
    try {
      const forRole = (role: "implementer" | "tester") => {
        const row = sessionSkills({ kind: "phase-worker", role, tree: "DSP-1", issue: "DSP-1" });
        return collections.collection(row.key, row.skills);
      };
      const implementer = forRole("implementer");
      const tester = forRole("tester");
      expect(readdirSync(implementer)).toContain("legion-retro");
      expect(readdirSync(tester)).not.toContain("legion-retro");
      expect(statSync(path.join(implementer, "legion-retro", "SKILL.md")).size).toBeGreaterThan(0);
      for (const collection of [implementer, tester]) {
        const skill = path.join(collection, "legion-fast-feedback", "SKILL.md");
        expect(statSync(skill).size).toBeGreaterThan(0);
      }
    } finally {
      collections.dispose();
    }
    expect({ bytes: readFileSync(file, "utf8"), ctime: statSync(file).ctimeMs }).toEqual(before);

    const consumer = path.join(work, "consumer");
    mkdirSync(consumer);
    writeFileSync(
      path.join(consumer, "package.json"),
      '{"name":"pi-legion-consumer","private":true}\n'
    );
    const install = Bun.spawnSync(
      [process.execPath, "add", "--offline", "--ignore-scripts", "--linker=hoisted", tarball],
      {
        cwd: consumer,
        env: {
          ...process.env,
          HOME: consumer,
          BUN_INSTALL_CACHE_DIR: path.join(work, "empty-cache"),
        },
        stderr: "pipe",
      }
    );
    expect({
      exit: install.exitCode,
      stderr: install.exitCode === 0 ? "" : install.stderr.toString(),
    }).toEqual({ exit: 0, stderr: "" });
    const installed = path.join(consumer, "node_modules/@sjawhar/pi-legion");
    for (const skill of [
      "compound-engineering/skills/ce-doc-review/SKILL.md",
      "superpowers/skills/brainstorming/SKILL.md",
    ]) {
      const file = `node_modules/${skill}`;
      const archived = Bun.spawnSync(["tar", "xzOf", tarball, `package/${file}`], {
        stderr: "pipe",
      });
      expect({ exit: archived.exitCode, stderr: archived.stderr.toString() }).toEqual({
        exit: 0,
        stderr: "",
      });
      expect(readFileSync(path.join(installed, file)).equals(archived.stdout)).toBe(true);
    }
  }, 120_000);

  test.each([
    ["the root install", "no-install", [], "node_modules"],
    [
      "the package install",
      "no-package-modules",
      ["node_modules"],
      "packages/pi-legion/node_modules",
    ],
  ] as const)(
    "refuses to pack a checkout missing %s before staging",
    (_, name, present, missing) => {
      const checkout = path.join(work, name, "checkout");
      const script = path.join(checkout, PACK_SCRIPT);
      mkdirSync(path.dirname(script), { recursive: true });
      copyFileSync(path.join(REPO_ROOT, PACK_SCRIPT), script);
      mkdirSync(path.join(checkout, "packages/pi-legion"), { recursive: true });
      for (const dir of present) mkdirSync(path.join(checkout, dir));
      const out = path.join(checkout, "..", "out");
      const pack = Bun.spawnSync(["bash", script, "pi-legion", out], {
        env: { ...process.env, TMPDIR: path.join(checkout, "..", "no-tmp") },
        stderr: "pipe",
      });
      expect(pack.exitCode).toBe(2);
      expect(pack.stdout.toString()).toBe("");
      const refusal = pack.stderr.toString();
      expect(refusal).toContain(`${path.join(checkout, missing)} is missing`);
      expect(refusal).toContain("bun install --frozen-lockfile");
      expect(readdirSync(out)).toEqual([]);
    }
  );
});
