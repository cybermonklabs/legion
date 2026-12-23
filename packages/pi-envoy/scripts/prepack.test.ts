import { afterAll, beforeAll, describe, expect, test } from "bun:test";

import { chmodSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { chmod, readdir, readFile, stat } from "node:fs/promises";
import * as path from "node:path";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const manifest: {
  readonly name: string;
  readonly omp?: {
    readonly extensions?: readonly string[];
    readonly skills?: readonly string[];
  };
} = JSON.parse(readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8"));

describe("omp.skills / prepack manifest contract", () => {
  test("package.json declares omp.skills alongside omp.extensions, both pointing into dist/", () => {
    expect(manifest.omp?.skills).toEqual(["dist/skills"]);
    expect(manifest.omp?.extensions?.every((entry) => entry.startsWith("extensions/"))).toBe(true);
  });

  describe("the staged skills", () => {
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
  test("the prepack gives each bundle its own metafile and reads both for the notices", async () => {
    const lines = (await readFile(path.join(REPO_ROOT, "scripts/pi-plugin-prepack.sh"), "utf8"))
      .split("\n")
      .map((line) => line.trimStart());
    const envoy = lines.find((line) => line.startsWith("bun build extensions/envoy.ts "));
    const dispatch = lines.find(
      (line) => !line.startsWith("#") && line.includes("build-dispatch-cli.sh")
    );
    expect(lines.some((line) => line.includes("bin/dispatch.ts"))).toBe(false);
    const metafiles = [envoy, dispatch].map(
      (line) => /"(\$metafiles\/[^"]+)"/.exec(line ?? "")?.[1]
    );
    expect(metafiles.every((metafile) => metafile !== undefined)).toBe(true);
    expect(new Set(metafiles).size).toBe(2);
    const notices = lines.find((line) => line.includes("third-party-notices.ts"));
    for (const metafile of metafiles) expect(notices).toContain(`"${metafile}"`);
  });

  describe("the packed tarball", () => {
    const work = temporaryDirectory("pi-envoy-pack", {
      root: bunModuleRoot({ outsideRepository: true }),
    });
    let tarball = "";
    let unpacked = "";
    let noInstallPath = "";
    const plantedModes = new Map<string, number>();

    beforeAll(async () => {
      for (const dir of [PACKAGE_ROOT, path.join(PACKAGE_ROOT, "bin")]) {
        for (const name of await readdir(dir)) {
          const file = path.join(dir, name);
          const entry = await stat(file);
          if (!entry.isFile()) continue;
          plantedModes.set(file, entry.mode & 0o7777);
          await chmod(file, (entry.mode & 0o7777) | 0o020);
        }
      }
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
      expect(entry("dist/dispatch.js")).toStartWith("-rw-r--r-- ");
      const writable = listing.filter((line) => /^.{5}w|^.{8}w/.test(line));
      expect(writable).toEqual([]);

      expect(await readdir(path.join(unpacked, "bin"))).toEqual(["dispatch"]);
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

    test("bin/dispatch started by a relative path from the plugin's directory runs under an exported CDPATH", () => {
      const help = Bun.spawnSync(["sh", "-c", 'cd "$1" && bin/dispatch --help', "sh", unpacked], {
        env: {
          PATH: `${path.dirname(process.execPath)}:${process.env.PATH ?? ""}`,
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
