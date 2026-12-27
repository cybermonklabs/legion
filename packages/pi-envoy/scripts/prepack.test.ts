import { afterAll, beforeAll, describe, expect, test } from "bun:test";

import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { chmod, readdir, stat } from "node:fs/promises";
import * as path from "node:path";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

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
    const built = path.join(work, "built");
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
      const buildBin = path.join(work, "build-bin");
      mkdirSync(buildBin);
      mkdirSync(built);
      writeFileSync(
        path.join(buildBin, "bun"),
        `#!/bin/sh
set -e
${shellQuote(process.execPath)} "$@" || exit "$?"
if [ "\${1-}" = build ]; then
  for arg do
    case "$arg" in
      --metafile=*) cp "\${arg#--metafile=}" ${shellQuote(built)}/ ;;
    esac
  done
  for bundle in dist/*.js; do
    [ ! -f "$bundle" ] || cp "$bundle" ${shellQuote(built)}/
  done
fi
`
      );
      chmodSync(path.join(buildBin, "bun"), 0o755);
      const buildEnvironment = path.join(work, "build-environment.sh");
      writeFileSync(buildEnvironment, `export PATH=${shellQuote(buildBin)}:"$PATH"\n`);
      const pack = Bun.spawnSync(
        [
          "bash",
          "-c",
          'umask 0002 && exec bash "$0" "$@"',
          path.join(REPO_ROOT, "scripts/e2e/lib/pack-plugin.sh"),
          "pi-envoy",
          path.join(work, "out"),
        ],
        {
          stderr: "pipe",
          env: {
            ...process.env,
            PATH: `${buildBin}:${process.env.PATH ?? ""}`,
            BASH_ENV: buildEnvironment,
          },
        }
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
      for (const bundle of ["envoy", "dispatch"]) {
        const metadata: { inputs: Record<string, unknown> } = JSON.parse(
          readFileSync(path.join(built, `${bundle}.json`), "utf8")
        );
        expect(readFileSync(path.join(unpacked, "dist", `${bundle}.js`))).toEqual(
          readFileSync(path.join(built, `${bundle}.js`))
        );
        const inlined = new Set(
          Object.keys(metadata.inputs).flatMap((input) => {
            const name = /^(?:.*\/)?node_modules\/((?:@[^/]+\/)?[^/]+)\//.exec(input)?.[1];
            return name === undefined ? [] : [name];
          })
        );
        expect({ bundle, inlines: inlined.size > 0 }).toEqual({ bundle, inlines: true });
        expect({ bundle, unlisted: [...inlined].filter((name) => !listed.has(name)) }).toEqual({
          bundle,
          unlisted: [],
        });
      }
    });
  });
});
