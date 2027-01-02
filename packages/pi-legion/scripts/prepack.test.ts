import { describe, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import * as path from "node:path";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import { runReportingProcess } from "@legion/pi-shared/test/report-process";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SkillCollections, sessionSkills } from "../src/role-skills";
import { PACKED_CONTRACT_MARKER } from "../test/packed-contract";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const PACK_SCRIPT = "scripts/e2e/lib/pack-plugin.sh";

describe("the e2e pack (scripts/e2e/lib/pack-plugin.sh)", () => {
  const work = temporaryDirectory("pi-legion-pack", { real: true });
  test("packs from a copy and the installed artifact supplies role skills, the API contract and preload", async () => {
    useRowGuard(120_000);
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
      "preload/launched-agent.ts",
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

    const declaredPack = Bun.spawnSync(
      [
        "bash",
        path.join(REPO_ROOT, PACK_SCRIPT),
        "pi-legion",
        path.join(work, "declared"),
        "--daemon-contract",
        "7",
      ],
      { stderr: "pipe" }
    );
    expect({
      exit: declaredPack.exitCode,
      stderr: declaredPack.exitCode === 0 ? "" : declaredPack.stderr.toString(),
    }).toEqual({ exit: 0, stderr: "" });
    const declaredTarball = declaredPack.stdout.toString().trim();
    const declared = JSON.parse(
      Bun.spawnSync(["tar", "xzOf", declaredTarball, "package/package.json"]).stdout.toString()
    ) as PluginManifest & { omp?: { extensions?: string[] } };
    expect(declared.legion?.daemonApiVersion).toBe(7);
    const declaredUnpacked = path.join(work, "declared-unpacked");
    mkdirSync(declaredUnpacked);
    const declaredUnpack = Bun.spawnSync(["tar", "xzf", declaredTarball, "-C", declaredUnpacked], {
      stderr: "pipe",
    });
    expect(declaredUnpack.exitCode, declaredUnpack.stderr.toString()).toBe(0);
    const entry = declared.omp?.extensions?.[0];
    if (entry === undefined) throw new Error("packed manifest names no extension bundle");
    const reported = await runReportingProcess({
      script: path.join(PACKAGE_ROOT, "test/packed-contract.ts"),
      args: [path.join(declaredUnpacked, "package", entry)],
      marker: PACKED_CONTRACT_MARKER,
      what: "the packed Legion plugin's daemon registration",
      cwd: PACKAGE_ROOT,
    });
    expect(reported).toEqual({ header: "7", body: 7 });
  }, 120_000);

  const cleanupWork = temporaryDirectory("pi-legion-pack-cleanup", {
    root: bunModuleRoot({ outsideRepository: true }),
  });

  test.each([
    ["read-only", 0o555],
    ["writable", 0o755],
  ] as const)("removes the pack stage with a %s installed directory", (kind, mode) => {
    const root = path.join(cleanupWork, kind);
    const checkout = path.join(root, "checkout");
    const plugin = path.join(checkout, "packages/pi-legion");
    const dependency = path.join(root, "dependency");
    const dependencyName = "pack-cleanup-fixture";
    const installed = path.join(dependency, "package.json");
    const script = path.join(checkout, PACK_SCRIPT);
    const tmp = path.join(root, "tmp");
    for (const directory of [
      path.dirname(script),
      path.join(checkout, "node_modules"),
      path.join(plugin, "node_modules"),
      dependency,
      tmp,
    ]) {
      mkdirSync(directory, { recursive: true });
    }
    copyFileSync(path.join(REPO_ROOT, PACK_SCRIPT), script);
    for (const name of ["bundled-dependencies.ts", "third-party-notices.ts"]) {
      symlinkSync(path.join(REPO_ROOT, "scripts", name), path.join(checkout, "scripts", name));
    }
    symlinkSync(dependency, path.join(plugin, "node_modules", "not-bundled"));
    symlinkSync(dependency, path.join(plugin, "node_modules", dependencyName));
    writeFileSync(installed, JSON.stringify({ name: dependencyName, version: "1.0.0" }));
    writeFileSync(
      path.join(plugin, "package.json"),
      JSON.stringify({
        name: "pi-legion-pack-fixture",
        version: "1.0.0",
        omp: { extensions: ["extensions/legion.ts"] },
        dependencies: { [dependencyName]: "1.0.0" },
        bundledDependencies: [dependencyName],
      })
    );
    chmodSync(dependency, mode);
    const before = statSync(dependency);
    const pack = Bun.spawnSync(
      ["bash", script, "pi-legion", path.join(root, "out"), "--daemon-contract", "7"],
      { env: { ...process.env, TMPDIR: tmp }, stderr: "pipe" }
    );
    expect(pack.exitCode, pack.stderr.toString()).toBe(0);
    const tarball = pack.stdout.toString().trim();
    const packed = Bun.spawnSync([
      "tar",
      "xzOf",
      tarball,
      `package/node_modules/${dependencyName}/package.json`,
    ]);
    expect(packed.exitCode, packed.stderr.toString()).toBe(0);
    expect(packed.stdout.toString()).toBe(readFileSync(installed, "utf8"));
    expect(readdirSync(tmp)).toEqual([]);
    const after = statSync(dependency);
    expect({ mode: after.mode, ctime: after.ctimeMs }).toEqual({
      mode: before.mode,
      ctime: before.ctimeMs,
    });
  });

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
