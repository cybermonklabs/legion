import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync } from "node:fs";
import * as path from "node:path";
import { daemonContract, type PluginManifest } from "@legion/contracts/daemon-contract";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const PACK_SCRIPT = "scripts/e2e/lib/pack-plugin.sh";
const manifest: {
  readonly name: string;
  readonly omp?: {
    readonly extensions?: readonly string[];
    readonly skills?: readonly string[];
  };
  readonly legion?: { readonly skills?: readonly string[] };
  readonly scripts?: Record<string, string>;
} = JSON.parse(readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8"));

describe("the skills this plugin ships and the prepack manifest contract", () => {
  test("the manifest declares no omp.skills: this plugin's extension gives each role its row", () => {
    expect(manifest.omp?.skills).toBeUndefined();
    expect(manifest.legion?.skills).toEqual(["dist/skills"]);
    expect(manifest.omp?.extensions?.every((entry) => entry.startsWith("extensions/"))).toBe(true);
  });

  test("prepack is the shared script, and postpack removes the directory it stages", () => {
    expect(manifest.scripts?.prepack).toBe("../../scripts/pi-plugin-prepack.sh");
    expect(manifest.scripts?.postpack).toBe("rm -rf dist/skills");
  });

  describe("the staged skills", () => {
    let staged = "";
    beforeAll(() => {
      staged = stageSkills(manifest.name);
    });
    afterAll(() => {
      if (staged !== "") rmSync(path.dirname(staged), { recursive: true, force: true });
    });

    test("are the Legion skills the role skill table's rows name, and no other skills", () => {
      expect(readdirSync(staged).sort()).toEqual([...everyRowSkills().legion]);
    });
  });
});

describe("the e2e pack (scripts/e2e/lib/pack-plugin.sh)", () => {
  const work = temporaryDirectory("pi-legion-pack", { real: true });
  test("packs from a copy: the checkout's manifest keeps its bytes and its change time, and the packed one declares this tree's contract and ships the preload module", () => {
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
    const packed = JSON.parse(
      Bun.spawnSync(["tar", "xzOf", tarball, "package/package.json"]).stdout.toString()
    ) as PluginManifest;
    expect(packed.legion?.daemonApiVersion).toBe(
      daemonContract(JSON.parse(before.bytes) as PluginManifest, import.meta.dir)
    );
    const listing = Bun.spawnSync(["tar", "tzf", tarball], { stderr: "pipe" });
    expect({ exit: listing.exitCode, stderr: listing.stderr.toString() }).toEqual({
      exit: 0,
      stderr: "",
    });
    expect(listing.stdout.toString().split("\n")).toContain("package/preload/not-dumpable.ts");
    expect(listing.stdout.toString().split("\n")).toContain("package/agents/spec-reviewer.md");
    expect(listing.stdout.toString().split("\n")).toContain("package/agents/deep-worker.md");
    expect({ bytes: readFileSync(file, "utf8"), ctime: statSync(file).ctimeMs }).toEqual(before);
  }, 120_000);

  test("refuses a checkout missing the root's or the package's node_modules, naming it and the install, before it stages anything", () => {
    const cases: { checkout: string; present: string[]; missing: string }[] = [
      { checkout: path.join(work, "no-install", "checkout"), present: [], missing: "node_modules" },
      {
        checkout: path.join(work, "no-package-modules", "checkout"),
        present: ["node_modules"],
        missing: "packages/pi-legion/node_modules",
      },
    ];
    const runs = cases.map(({ checkout, present, missing }) => {
      const script = path.join(checkout, PACK_SCRIPT);
      mkdirSync(path.dirname(script), { recursive: true });
      copyFileSync(path.join(REPO_ROOT, PACK_SCRIPT), script);
      mkdirSync(path.join(checkout, "packages/pi-legion"), { recursive: true });
      for (const dir of present) mkdirSync(path.join(checkout, dir));
      const pack = Bun.spawnSync(["bash", script, "pi-legion", path.join(checkout, "..", "out")], {
        env: { ...process.env, TMPDIR: path.join(checkout, "..", "no-tmp") },
        stderr: "pipe",
      });
      return {
        got: {
          exit: pack.exitCode,
          stdout: pack.stdout.toString(),
          stderr: pack.stderr.toString(),
        },
        want: {
          exit: 2,
          stdout: "",
          stderr: [
            `pack-plugin: ${path.join(checkout, missing)} is missing: run \`bun install --frozen-lockfile\` at the checkout's root ${checkout}, then pack again`,
            `usage: ${script} <pi-envoy|pi-legion> <out dir>`,
            "",
          ].join("\n"),
        },
      };
    });
    expect(runs.map(({ got }) => got)).toEqual(runs.map(({ want }) => want));
  });
});
