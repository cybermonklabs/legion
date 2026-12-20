import { afterAll, beforeAll, describe, expect, test } from "bun:test";

import {
  chmodSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { chmod, readdir, readFile, stat } from "node:fs/promises";
import * as path from "node:path";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft } from "@legion/test-fixtures/wait";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const manifest: {
  readonly name: string;
  readonly omp?: {
    readonly extensions?: readonly string[];
    readonly skills?: readonly string[];
  };
  readonly scripts?: Record<string, string>;
} = JSON.parse(readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8"));

describe("omp.skills / prepack manifest contract", () => {
  test("package.json declares omp.skills alongside omp.extensions, both pointing into dist/", () => {
    // omp discovers plugin skills only at `<plugin root>/skills` or at directories the
    // manifest's `omp.skills` array names. This package ships skills at `dist/skills` (staged
    // there by the prepack, not the package root), so the manifest must name it explicitly —
    // dropping this field silently regresses every installed session back to no Dispatch skills.
    expect(manifest.omp?.skills).toEqual(["dist/skills"]);
    // The release workflow rewrites `omp.extensions` (only) to the packed bundle path right
    // before packing; `omp.skills` ships as committed, so it must already be the `dist/` path a
    // packed tarball actually contains, in both source and released manifests.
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

    test("are exactly this plugin's partition: the Dispatch and Envoy skills every session uses", () => {
      expect(readdirSync(staged).sort()).toEqual([
        "agent-secrets",
        "asd-ste100",
        "asking-well",
        "dispatch-first",
        "dispatch-writing-specs",
        "envoy",
        "plain-words",
        "spec-statement-review",
        "thermonuclear-code-quality",
        "thermonuclear-deep-review",
        "using-dispatch",
      ]);
    });
  });
});

describe("the dispatch CLI the package ships", () => {
  test("package.json ships bin/ and builds dist/dispatch.js with envoy-client's one builder", async () => {
    const manifest: {
      readonly files?: readonly string[];
      readonly scripts?: Record<string, string>;
    } = JSON.parse(await readFile(path.join(PACKAGE_ROOT, "package.json"), "utf8"));

    expect(manifest.files).toContain("bin");
    expect(manifest.scripts?.build).toContain("../envoy-client/scripts/build-dispatch-cli.sh dist");
    expect(manifest.scripts?.build).not.toContain("bin/dispatch.ts");
  });

  test("the prepack gives each bundle its own metafile and reads both for the notices", async () => {
    // A chained `bun run build --metafile=…` hands the flag to its last command only, so the
    // extension's packages would be missing from THIRD_PARTY_NOTICES.
    const lines = (await readFile(path.join(REPO_ROOT, "scripts/pi-plugin-prepack.sh"), "utf8"))
      .split("\n")
      .map((line) => line.trimStart());
    const envoy = lines.find((line) => line.startsWith("bun build extensions/envoy.ts "));
    const dispatch = lines.find(
      (line) => !line.startsWith("#") && line.includes("build-dispatch-cli.sh")
    );
    expect(lines.some((line) => line.includes("bin/dispatch.ts"))).toBe(false);
    // `--metafile="$metafiles/…"` for bun build, `"$metafiles/…"` as the builder's argument.
    const metafiles = [envoy, dispatch].map(
      (line) => /"(\$metafiles\/[^"]+)"/.exec(line ?? "")?.[1]
    );
    expect(metafiles.every((metafile) => metafile !== undefined)).toBe(true);
    expect(new Set(metafiles).size).toBe(2);
    const notices = lines.find((line) => line.includes("third-party-notices.ts"));
    for (const metafile of metafiles) expect(notices).toContain(`"${metafile}"`);
  });

  // One pack for the four rows below: each `bun pm pack` runs the prepack's two bundles, in a
  // staged copy of the package (pack-plugin.sh), never in this checkout. The rows share its tarball
  // and the tree it unpacks to.
  describe("the packed tarball", () => {
    // Packed the way the release packs (scripts/e2e/lib/pack-plugin.sh), so this is the tarball an
    // installed plugin unpacks.
    // The unpacked bin/dispatch runs its bundle with bun, so its path holds no '?' or '\'; and
    // it sits outside the repository, so the bundle resolves no package from the repository's
    // node_modules and the row reads only what the tarball carries (`bunModuleRoot`).
    const work = temporaryDirectory("pi-envoy-pack", {
      root: bunModuleRoot({ outsideRepository: true }),
    });
    let tarball = "";
    let unpacked = "";
    // The PATH bin/dispatch runs under: its `bun` is this Bun with auto-install off
    // (`--no-install`), so a package the bundle does not carry is not fetched in its place and the
    // run fails as it would on a machine with no registry to reach.
    let noInstallPath = "";
    const plantedModes = new Map<string, number>();

    beforeAll(async () => {
      // A checkout made under umask 0002, the one a systemd user unit runs with, leaves group write
      // on every file it writes. The row makes that checkout itself, whatever umask checked this
      // one out: each file of the package root and of bin/ gets group write until the pack is done
      // (git keeps no group bit, so `git status` does not change). The pack also runs under umask
      // 0002, so what the build writes is group-writable too. The modes the tarball carries below
      // then come from the prepack's own normalization alone.
      for (const dir of [PACKAGE_ROOT, path.join(PACKAGE_ROOT, "bin")]) {
        for (const name of await readdir(dir)) {
          const file = path.join(dir, name);
          const entry = await stat(file);
          if (!entry.isFile()) continue;
          plantedModes.set(file, entry.mode & 0o7777);
          await chmod(file, (entry.mode & 0o7777) | 0o020);
        }
      }
      // The planting took: the files every pack ships, whatever `files` says, and the executable
      // the package ships are group-writable now, as a umask 0002 checkout leaves them.
      const notGroupWritable: string[] = [];
      for (const file of ["package.json", "README.md", "bin/dispatch"]) {
        if (((await stat(path.join(PACKAGE_ROOT, file))).mode & 0o020) === 0)
          notGroupWritable.push(file);
      }
      expect(notGroupWritable).toEqual([]);
      const pack = Bun.spawnSync(
        [
          "bash",
          "-c",
          'umask 0002 && exec bash "$0" "$@"',
          path.join(REPO_ROOT, "scripts/e2e/lib/pack-plugin.sh"),
          "pi-envoy",
          path.join(work, "out"),
        ],
        { stderr: "pipe" }
      );
      expect({
        exit: pack.exitCode,
        stderr: pack.exitCode === 0 ? "" : pack.stderr.toString(),
      }).toEqual({ exit: 0, stderr: "" });
      tarball = pack.stdout.toString().trim();
      unpacked = path.join(work, "plugin");
      mkdirSync(unpacked, { recursive: true });
      expect(
        Bun.spawnSync(["tar", "xzf", tarball, "-C", unpacked, "--strip-components=1"]).exitCode
      ).toBe(0);
      const bin = path.join(work, "no-install-bin");
      mkdirSync(bin);
      writeFileSync(
        path.join(bin, "bun"),
        `#!/bin/sh\nexec ${shellQuote(process.execPath)} --no-install "$@"\n`
      );
      chmodSync(path.join(bin, "bun"), 0o755);
      noInstallPath = `${bin}:${process.env.PATH ?? ""}`;
    });

    afterAll(async () => {
      for (const [file, mode] of plantedModes) await chmod(file, mode);
    });

    // The control for the row below: the same bin/dispatch over a bundle that imports a package it
    // does not carry fails under that PATH, where plain bun would install the package and pass.
    test("a bin/dispatch whose bundle lacks a package fails under that PATH", () => {
      const plugin = path.join(work, "lacking");
      mkdirSync(path.join(plugin, "bin"), { recursive: true });
      mkdirSync(path.join(plugin, "dist"), { recursive: true });
      writeFileSync(
        path.join(plugin, "bin/dispatch"),
        readFileSync(path.join(unpacked, "bin/dispatch"))
      );
      chmodSync(path.join(plugin, "bin/dispatch"), 0o755);
      writeFileSync(
        path.join(plugin, "dist/dispatch.js"),
        'import isNumber from "is-number";\nconsole.log(isNumber(1));\n'
      );
      const run = Bun.spawnSync([path.join(plugin, "bin/dispatch")], {
        env: { PATH: noInstallPath, HOME: work },
      });
      expect(run.exitCode).not.toBe(0);
      expect(run.stderr.toString()).toContain("is-number");
    });

    test("carries an executable bin/dispatch that runs the bundled CLI", async () => {
      const listing = Bun.spawnSync(["tar", "tvzf", tarball]).stdout.toString().split("\n");
      const entry = (name: string) => listing.find((line) => line.endsWith(` package/${name}`));
      expect(entry("bin/dispatch")).toStartWith("-rwxr-xr-x ");
      expect(entry("bin/omp-session-import")).toStartWith("-rwxr-xr-x ");
      expect(entry("dist/dispatch.js")).toStartWith("-rw-r--r-- ");
      expect(entry("dist/session-front-door.js")).toStartWith("-rw-r--r-- ");
      expect(entry("dist/omp-session-import.js")).toStartWith("-rw-r--r-- ");
      // No packed file or directory is writable by group or others, whatever umask packed it.
      const writable = listing.filter((line) => /^.{5}w|^.{8}w/.test(line));
      expect(writable).toEqual([]);

      expect((await readdir(path.join(unpacked, "bin"))).sort()).toEqual([
        "dispatch",
        "omp-session-import",
      ]);
      const help = Bun.spawnSync([path.join(unpacked, "bin/dispatch"), "--help"], {
        env: {
          ...bunCacheOff,
          PATH: noInstallPath,
          HOME: work,
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: "pack-check",
        },
      });

      expect(help.exitCode).toBe(0);
      expect(help.stdout.toString()).toStartWith("Usage: dispatch ");
    });
    test("the packed provider and npm-linked command reach the authenticated session store", async () => {
      const packedManifest: { bin?: Record<string, string> } = JSON.parse(
        await readFile(path.join(unpacked, "package.json"), "utf8")
      );
      const importBin = packedManifest.bin?.["omp-session-import"];
      expect(importBin).toBe("bin/omp-session-import");
      if (!importBin) throw new Error("packed package does not declare omp-session-import");
      const bin = path.join(work, "npm-bin");
      mkdirSync(bin);
      const command = path.join(bin, "omp-session-import");
      symlinkSync(path.relative(bin, path.join(unpacked, importBin)), command);
      // The client package's own command for these files: its directory, whose bunfig.toml loads the
      // row-deadline marks, and its test:main guard.
      const suite = Bun.spawn(
        [process.execPath, "test", "--timeout", "45000", "session-front-door"],
        {
          cwd: path.join(REPO_ROOT, "packages/envoy-client"),
          env: {
            ...process.env,
            ...bunCacheOff,
            PATH: noInstallPath,
            LEGION_TEST_SESSION_PROVIDER: path.join(unpacked, "dist/session-front-door.js"),
            LEGION_TEST_OMP_SESSION_IMPORT: command,
          },
          stdout: "pipe",
          stderr: "pipe",
          signal: AbortSignal.timeout(timeLeft()),
        }
      );
      const [stdout, stderr, exit] = await Promise.all([
        new Response(suite.stdout).text(),
        new Response(suite.stderr).text(),
        suite.exited,
      ]);
      expect({ exit, output: exit === 0 ? "" : `${stdout}\n${stderr}` }).toEqual({
        exit: 0,
        output: "",
      });
    });

    // A shell profile may export CDPATH=.:<dirs>; a `cd` whose operand CDPATH resolves prints the
    // directory it entered, which the shim's `$(cd … && pwd)` would then hold as well.
    test("bin/dispatch started by a relative path from the plugin's directory runs under an exported CDPATH", () => {
      const help = Bun.spawnSync(["sh", "-c", 'cd "$1" && bin/dispatch --help', "sh", unpacked], {
        env: {
          PATH: process.env.PATH ?? "",
          HOME: work,
          CDPATH: ".",
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: "pack-check",
        },
      });
      expect({
        exitCode: help.exitCode,
        stderr: help.stderr.toString(),
        usage: help.stdout.toString().startsWith("Usage: dispatch "),
      }).toEqual({ exitCode: 0, stderr: "", usage: true });
    });
  });
});
