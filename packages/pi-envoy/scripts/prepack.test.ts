import { afterAll, beforeAll, describe, expect, test } from "bun:test";

import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { chmod, readdir, stat } from "node:fs/promises";
import * as path from "node:path";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft } from "@legion/test-fixtures/wait";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const manifest: { readonly name: string } = JSON.parse(
  readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8")
);

describe("the dispatch CLI the package ships", () => {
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

    test("carries an executable bin/dispatch that runs the bundled CLI", () => {
      const listing = Bun.spawnSync(["tar", "tvzf", tarball]).stdout.toString().split("\n");
      const entry = (name: string) => listing.find((line) => line.endsWith(` package/${name}`));
      expect(entry("bin/dispatch")).toStartWith("-rwxr-xr-x ");
      expect(entry("dist/dispatch.js")).toStartWith("-rw-r--r-- ");
      expect(entry("dist/session-front-door.js")).toStartWith("-rw-r--r-- ");
      const writable = listing.filter((line) => /^.{5}w|^.{8}w/.test(line));
      expect(writable).toEqual([]);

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
    test("the packed provider and npm-linked commands reach the authenticated session store", async () => {
      const packedManifest: { bin: Record<string, string> } = JSON.parse(
        readFileSync(path.join(unpacked, "package.json"), "utf8")
      );
      const names = [
        "omp-session-store-canary",
        "omp-session-store-check",
        "omp-session-store-lease-check",
      ];
      expect((await readdir(path.join(unpacked, "bin"))).sort()).toEqual(["dispatch", ...names]);
      expect(Object.keys(packedManifest.bin).sort()).toEqual(names);
      const bin = path.join(work, "npm-bin");
      mkdirSync(bin);
      for (const name of names) {
        const target = path.join(unpacked, packedManifest.bin[name]);
        symlinkSync(path.relative(bin, target), path.join(bin, name));
        const help = Bun.spawnSync([path.join(bin, name), "--help"], {
          env: { ...bunCacheOff, PATH: noInstallPath, HOME: work },
        });
        expect({
          exit: help.exitCode,
          usage: help.stdout.toString().includes("--session"),
        }).toEqual({
          exit: 0,
          usage: true,
        });
      }
      const suite = Bun.spawn(
        [
          process.execPath,
          "test",
          "--timeout",
          "45000",
          "--path-ignore-patterns",
          "pod-fan-boundary.test.ts",
          "session-front-door",
        ],
        {
          cwd: path.join(REPO_ROOT, "packages/envoy-client"),
          env: {
            ...process.env,
            ...bunCacheOff,
            PATH: `${bin}:${noInstallPath}`,
            LEGION_TEST_SESSION_PROVIDER: path.join(unpacked, "dist/session-front-door.js"),
            LEGION_TEST_PACKED_SESSION_COMMANDS: "1",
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

    test("the packed manifest points the host at its bundle and at every skill of the plugin's partition", () => {
      const packed: {
        readonly omp: {
          readonly extensions: readonly string[];
          readonly skills: readonly string[];
        };
      } = JSON.parse(readFileSync(path.join(unpacked, "package.json"), "utf8"));
      expect(
        packed.omp.extensions.filter((entry) => !existsSync(path.join(unpacked, entry)))
      ).toEqual([]);
      const staged = stageSkills(manifest.name);
      try {
        const partition = readdirSync(staged).sort();
        expect(partition.length).toBeGreaterThan(0);
        expect(partition).toContain("dispatch-decision-support");
        for (const directory of packed.omp.skills) {
          const shipped = path.join(unpacked, directory);
          expect(readdirSync(shipped).sort()).toEqual(partition);
          expect(
            partition.filter((skill) => !existsSync(path.join(shipped, skill, "SKILL.md")))
          ).toEqual([]);
        }
        expect(packed.omp.skills.length).toBeGreaterThan(0);
      } finally {
        rmSync(path.dirname(staged), { recursive: true, force: true });
      }
    });

    test("the notices name every third-party package each shipped bundle inlines", () => {
      const notices = readFileSync(path.join(unpacked, "dist/THIRD_PARTY_NOTICES"), "utf8");
      const listed = new Set(
        notices.split("\n").flatMap((line) => {
          const name = /^((?:@[^/\s]+\/)?[^@\s/]+)@\d/.exec(line)?.[1];
          return name === undefined ? [] : [name];
        })
      );
      for (const bundle of [
        "dist/envoy.js",
        "dist/dispatch.js",
        "dist/session-front-door.js",
        "bin/omp-session-store-canary",
        "bin/omp-session-store-check",
        "bin/omp-session-store-lease-check",
      ]) {
        const code = readFileSync(path.join(unpacked, bundle), "utf8");
        const inlined = new Set(
          [...code.matchAll(/^\/\/ \S*node_modules\/((?:@[^/]+\/)?[^/]+)\//gm)].map(
            (match) => match[1] as string
          )
        );
        if (bundle.startsWith("dist/") && bundle !== "dist/session-front-door.js")
          expect({ bundle, inlines: inlined.size > 0 }).toEqual({ bundle, inlines: true });
        expect({ bundle, unlisted: [...inlined].filter((name) => !listed.has(name)) }).toEqual({
          bundle,
          unlisted: [],
        });
      }
    });
  });
});
