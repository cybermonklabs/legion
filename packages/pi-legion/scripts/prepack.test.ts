import { describe, expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync, statSync } from "node:fs";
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
  }, 120_000);

  test("--daemon-contract 7 packs a pi-legion whose package.json and bundle both declare contract 7", () => {
    const out = path.join(work, "declared");
    const pack = Bun.spawnSync(
      ["bash", path.join(REPO_ROOT, PACK_SCRIPT), "pi-legion", out, "--daemon-contract", "7"],
      { stderr: "pipe" }
    );
    expect({
      exit: pack.exitCode,
      stderr: pack.exitCode === 0 ? "" : pack.stderr.toString(),
    }).toEqual({ exit: 0, stderr: "" });
    const tarball = pack.stdout.toString().trim();
    const packed = JSON.parse(
      Bun.spawnSync(["tar", "xzOf", tarball, "package/package.json"]).stdout.toString()
    ) as PluginManifest & { omp?: { extensions?: string[] } };
    expect(packed.legion?.daemonApiVersion).toBe(7);
    const bundle = Bun.spawnSync(
      ["tar", "xzOf", tarball, `package/${packed.omp?.extensions?.[0]}`],
      {
        stderr: "pipe",
      }
    );
    expect({ exit: bundle.exitCode, stderr: bundle.stderr.toString() }).toEqual({
      exit: 0,
      stderr: "",
    });
    expect(
      [...bundle.stdout.toString().matchAll(/daemonApiVersion: (\d+)/g)].map((found) => found[1])
    ).toEqual(["7"]);
  }, 120_000);

  test.each([
    ["a value that is no number", "pi-legion", "abc"],
    ["zero", "pi-legion", "0"],
    ["pi-envoy, which speaks no contract", "pi-envoy", "7"],
  ] as const)("refuses --daemon-contract for %s before it makes anything", (_, plugin, value) => {
    const out = path.join(work, "refused", `${plugin}-${value}`);
    const pack = Bun.spawnSync(
      ["bash", path.join(REPO_ROOT, PACK_SCRIPT), plugin, out, "--daemon-contract", value],
      { stderr: "pipe" }
    );
    expect({
      exit: pack.exitCode,
      stdout: pack.stdout.toString(),
      namesTheOption: pack.stderr.toString().split("\n")[0]?.includes("--daemon-contract"),
      outMade: existsSync(out),
    }).toEqual({ exit: 2, stdout: "", namesTheOption: true, outMade: false });
  });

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
