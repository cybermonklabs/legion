import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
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
    // Oh My Pi scans every directory an `omp.skills` entry names for every session, so a skill
    // named there reaches every role whatever its row says. The extension's `resources_discover`
    // hook gives a session the skills of its own row instead (src/role-skills.ts), so the field
    // is absent and `legion.skills` tells the daemon's boot gate where the shipped skills are.
    expect(manifest.omp?.skills).toBeUndefined();
    expect(manifest.legion?.skills).toEqual(["dist/skills"]);
    // The release workflow rewrites `omp.extensions` to the packed bundle path right
    // before packing; `legion.skills` ships as committed, so it must already be the `dist/` path
    // a packed tarball actually contains, in both source and released manifests.
    expect(manifest.omp?.extensions?.every((entry) => entry.startsWith("extensions/"))).toBe(true);
  });

  test("prepack is the shared script, and postpack removes the directory it stages", () => {
    // The one script packs both plugins and holds the skills partition; `postpack` removes the
    // directory it staged so a dev checkout's `dist/` doesn't retain packed-only content after a
    // local `bun pm pack`.
    expect(manifest.scripts?.prepack).toBe("../../scripts/pi-plugin-prepack.sh");
    expect(manifest.scripts?.postpack).toBe("rm -rf dist/skills");
  });

  describe("the staged skills", () => {
    // Staged in a hook: Bun runs this body where the rows do not run, and a staging here would
    // outlive the run.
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
  // Catches: a pack that writes this checkout's manifest, even for the seconds it runs. A test of
  // this checkout that reads the committed manifest while a pack runs beside it (a skill-scenario
  // rig row builds a profile from this checkout under `bun test --parallel`) read the rewrite:
  // src/daemon-api-version.test.ts got `legion: { daemonApiVersion: <this tree's contract> }` and
  // took two merge groups out of the queue. Every write moves the file's change time, a rewrite that
  // puts the bytes back included, so the row fails such a pack too.
  // The preload module a microVM pod's shim names by its path under the image's unpacked package,
  // /opt/legion/pi-legion/preload/not-dumpable.ts (packages/daemon's AgentPreloadModule), is read
  // off the archive the release's steps make, not off the `files` list that should put it there.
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

    // A checkout-local dependency archive is not available to a consumer. Install the
    // same tarball outside the workspace with an empty cache and no registry fallback.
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

  // Catches: a pack from a checkout `bun install --frozen-lockfile` never ran in (a new worktree)
  // that stages it and fails in the prepack's build, on each import it cannot resolve. The script
  // finds the checkout from its own path, so each case runs a copy of it in a checkout of the case's
  // own, which holds the script, packages/pi-legion/ and in one case the root's node_modules. Its
  // TMPDIR does not exist, so the mktemp that makes the stage would fail: a refusal made after the
  // staging would never be reached, and the run would end on mktemp's error with status 1.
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
