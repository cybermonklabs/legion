import { beforeAll, describe, expect, test } from "bun:test";

import { throws } from "node:assert/strict";
import {
  chmodSync,
  closeSync,
  copyFileSync,
  cpSync,
  existsSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import * as path from "node:path";
import { stageSkills } from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { reportOfPath } from "../test/native-path-report";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const PACK_SCRIPT = "scripts/e2e/lib/pack-plugin.sh";
const PARSER_MARKER = "abrupt-closing-of-empty-comment";
const manifest: { readonly name: string } = JSON.parse(
  readFileSync(path.join(PACKAGE_ROOT, "package.json"), "utf8")
);

function makePackCheckout(checkout: string) {
  const plugin = path.join(checkout, "packages/pi-envoy");
  const script = path.join(checkout, PACK_SCRIPT);
  mkdirSync(plugin, { recursive: true });
  mkdirSync(path.dirname(script), { recursive: true });
  copyFileSync(path.join(REPO_ROOT, PACK_SCRIPT), script);

  for (const entry of [
    "bun.lock",
    "docs",
    "node_modules",
    "package.json",
    "patches",
    "plugins",
    "scripts/bundled-dependencies.ts",
    "scripts/node_modules",
    "scripts/package.json",
    "scripts/pi-plugin-prepack.sh",
    "scripts/plugin-skills.ts",
    "scripts/third-party-notices.ts",
    "skills",
  ]) {
    symlinkSync(path.join(REPO_ROOT, entry), path.join(checkout, entry));
  }
  for (const name of readdirSync(path.join(REPO_ROOT, "packages"))) {
    if (name === "pi-envoy") continue;
    const entry = path.join("packages", name);
    symlinkSync(path.join(REPO_ROOT, entry), path.join(checkout, entry));
  }
  for (const name of [
    "bunfig.toml",
    "extensions",
    "package.json",
    "README.md",
    "src",
    "tsconfig.json",
  ]) {
    cpSync(path.join(PACKAGE_ROOT, name), path.join(plugin, name), {
      dereference: true,
      recursive: true,
    });
  }
  symlinkSync(path.join(PACKAGE_ROOT, "node_modules"), path.join(plugin, "node_modules"));
  return { plugin, script };
}

function manifestState(file: string) {
  const { ctimeMs, ino, mode, mtimeMs } = lstatSync(file);
  return { bytes: readFileSync(file), ctimeMs, ino, mode, mtimeMs };
}

describe("the packed pi-envoy", () => {
  describe("the packed tarball", () => {
    const work = temporaryDirectory("pi-envoy-pack", {
      root: bunModuleRoot({ outsideRepository: true }),
    });
    let tarball = "";
    let unpacked = "";
    let noInstallPath = "";
    const built = path.join(work, "built");

    beforeAll(() => {
      const { plugin, script } = makePackCheckout(path.join(work, "checkout"));
      const readme = path.join(plugin, "README.md");
      chmodSync(readme, (statSync(readme).mode & 0o7777) | 0o220);
      expect(statSync(readme).mode & 0o220).toBe(0o220);
      const sourceManifest = path.join(plugin, "package.json");
      chmodSync(sourceManifest, 0o444);
      const beforePack = manifestState(sourceManifest);
      expect(beforePack.mode & 0o7777).toBe(0o444);
      if (process.geteuid?.() === 0) {
        if (process.env.GITHUB_ACTIONS === "true") {
          throw new Error("The read-only manifest control needs a non-root user");
        }
        console.warn(
          "pi-envoy pack: running as root; effective manifest write denial was not checked"
        );
      } else {
        throws(() => closeSync(openSync(sourceManifest, "r+")), { code: "EACCES" });
      }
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
          script,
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
      expect(manifestState(sourceManifest)).toEqual(beforePack);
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

    test("packs no TypeScript dispatch: no dist/dispatch.js and no bin/ until the release's carry adds the launcher", () => {
      const listing = Bun.spawnSync(["tar", "tvzf", tarball]).stdout.toString().split("\n");
      const entry = (name: string) => listing.find((line) => line.endsWith(` package/${name}`));
      expect(entry("package.json")).toStartWith("-rw-r--r-- ");
      expect(listing.filter((line) => /^.{5}w|^.{8}w/.test(line))).toEqual([]);
      expect(listing.filter((line) => / package\/(bin\/|dist\/dispatch\.js$)/.test(line))).toEqual([]);
      expect(existsSync(path.join(unpacked, "bin"))).toBe(false);
    });

    test("the packed manifest points the host at its bundle and at every skill of the plugin's partition", () => {
      const packed: {
        readonly omp: {
          readonly extensions: readonly string[];
          readonly skills: readonly string[];
        };
      } = JSON.parse(readFileSync(path.join(unpacked, "package.json"), "utf8"));
      expect(packed.omp.extensions).toHaveLength(1);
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

    test("the packed extension opens the native path where the session's token says so", async () => {
      const directory = path.join(work, "native-path");
      mkdirSync(directory);
      const entry = path.join(unpacked, "dist/envoy.js");
      expect((await reportOfPath(entry, "native", directory)).dialled).toBe("native");
    });

    test("the notices name every third-party package each shipped bundle inlines", () => {
      const notices = readFileSync(path.join(unpacked, "dist/THIRD_PARTY_NOTICES"), "utf8");
      const listed = new Set(
        notices.split("\n").flatMap((line) => {
          const name = /^((?:@[^/\s]+\/)?[^@\s/]+)@\d/.exec(line)?.[1];
          return name === undefined ? [] : [name];
        })
      );
      for (const bundle of ["envoy", "ask-form-question"]) {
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

    test("the bundle the host loads at start holds no HTML parser, and the form reader beside it reads an ask form in a process of its own", () => {
      const parserCode = path.join(
        path.dirname(Bun.resolveSync("parse5", PACKAGE_ROOT)),
        "common/error-codes.js"
      );
      expect(readFileSync(parserCode, "utf8")).toContain(PARSER_MARKER);
      const dist = path.join(unpacked, "dist");
      const reader = path.join(dist, "ask-form-question.js");
      expect({
        envoy: readFileSync(path.join(dist, "envoy.js"), "utf8").includes(PARSER_MARKER),
        reader: existsSync(reader) && readFileSync(reader, "utf8").includes(PARSER_MARKER),
      }).toEqual({ envoy: false, reader: true });

      const html = `<form>
        <p>Which branch ships?</p>
        <label><input type="radio" name="branch" value="a"> Main</label>
        <label><input type="radio" name="branch" value="b"> Release</label>
        <fieldset><legend>Checks</legend>
          <label><input type="checkbox" name="checks" value="u"> Unit</label>
          <label><input type="checkbox" name="checks" value="e"> End to end</label>
        </fieldset>
        <label for="why">Why?</label><textarea id="why" name="why"></textarea>
      </form>`;
      const read = Bun.spawnSync(
        [
          process.execPath,
          "--no-install",
          "-e",
          `process.stdout.write(JSON.stringify(require(${JSON.stringify(reader)}).askFormView(${JSON.stringify(html)})))`,
        ],
        { cwd: work, env: { ...bunCacheOff, PATH: noInstallPath, HOME: work }, stderr: "pipe" }
      );
      expect({ exit: read.exitCode, stderr: read.stderr.toString() }).toEqual({
        exit: 0,
        stderr: "",
      });
      expect(JSON.parse(read.stdout.toString())).toEqual({
        kind: "question",
        more: [
          { choices: ["Unit", "End to end"], multiple: true, question: "Checks" },
          { choices: [], question: "Why?" },
        ],
        question: { choices: ["Main", "Release"], question: "Which branch ships?" },
      });
    });
  });
});
