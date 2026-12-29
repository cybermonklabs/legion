import { beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import * as path from "node:path";
import {
  brokenSkillLinks,
  files,
  misnamedSkills,
  oversizedFiles,
  skillLinks,
} from "@legion/pi-shared/test/skills-guard";
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const PACKAGE_ROOT = path.resolve(import.meta.dir, "..");
const REPO_ROOT = path.resolve(PACKAGE_ROOT, "../..");
const SKILLS = path.join(REPO_ROOT, "skills");

interface PackedManifest {
  readonly omp: {
    readonly extensions?: readonly string[];
    readonly skills?: readonly string[];
    readonly bin?: readonly string[];
  };
}

describe("the packed @sjawhar/pi-dispatch", () => {
  const work = temporaryDirectory("pi-dispatch-pack", {
    root: bunModuleRoot({ outsideRepository: true }),
  });
  let tarball = "";
  let listing: string[] = [];
  let unpacked = "";
  let noInstallPath = "";

  beforeAll(() => {
    const pack = Bun.spawnSync(
      [
        "bash",
        "-c",
        'umask 0002 && exec bash "$0" "$@"',
        path.join(REPO_ROOT, "scripts/e2e/lib/pack-plugin.sh"),
        "pi-dispatch",
        path.join(work, "out"),
      ],
      { stderr: "pipe" }
    );
    expect({
      exit: pack.exitCode,
      stderr: pack.exitCode === 0 ? "" : pack.stderr.toString(),
    }).toEqual({ exit: 0, stderr: "" });
    tarball = pack.stdout.toString().trim();
    listing = Bun.spawnSync(["tar", "tvzf", tarball]).stdout.toString().split("\n");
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

  const entry = (name: string) => listing.find((line) => line.endsWith(` package/${name}`));

  test("ships an executable bin/dispatch, both bundles and their notices, none writable by group or others", () => {
    expect(entry("bin/dispatch")).toStartWith("-rwxr-xr-x ");
    for (const shipped of ["dist/dispatch.js", "dist/extension.js", "dist/THIRD_PARTY_NOTICES"]) {
      expect({ shipped, entry: entry(shipped)?.slice(0, 11) }).toEqual({
        shipped,
        entry: "-rw-r--r-- ",
      });
    }
    expect(listing.filter((line) => /^.{5}w|^.{8}w/.test(line))).toEqual([]);
    expect(readdirSync(path.join(unpacked, "bin"))).toEqual(["dispatch"]);
  });

  test("the packed manifest points the host at the bundled extension, the skills and bin/", () => {
    const packed: PackedManifest = JSON.parse(
      readFileSync(path.join(unpacked, "package.json"), "utf8")
    );
    expect(packed.omp).toEqual({
      extensions: ["dist/extension.js"],
      skills: ["dist/skills"],
      bin: ["bin"],
    });
    expect(existsSync(path.join(unpacked, "dist/extension.js"))).toBe(true);
  });

  test("dist/skills holds exactly the skills whose front matter names pi-dispatch, as the repository holds them", () => {
    const members = [
      "asd-ste100",
      "asking-well",
      "dispatch-decision-support",
      "dispatch-first",
      "dispatch-writing-specs",
      "plain-words",
      "spec-statement-review",
      "using-dispatch",
    ];
    const shipped = path.join(unpacked, "dist/skills");
    expect(readdirSync(shipped).sort()).toEqual(members);
    for (const skill of members) {
      const tree = (root: string) =>
        files(path.join(root, skill))
          .map((file) => [path.relative(root, file), readFileSync(file, "utf8")])
          .sort();
      expect(existsSync(path.join(shipped, skill, "SKILL.md"))).toBe(true);
      expect(tree(shipped)).toEqual(tree(SKILLS));
    }
  });

  test("the shipped skills pass the skills guards: names, skill:// links and spill size", () => {
    const shipped = path.join(unpacked, "dist/skills");
    expect(misnamedSkills(shipped)).toEqual([]);
    expect(brokenSkillLinks(skillLinks([shipped]), shipped)).toEqual([]);
    expect(oversizedFiles(shipped)).toEqual([]);
  });

  test("a bin/dispatch whose bundle lacks a package fails under the no-install PATH", () => {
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

  test("bin/dispatch --help runs the bundled command under the no-install PATH", () => {
    const help = Bun.spawnSync([path.join(unpacked, "bin/dispatch"), "--help"], {
      env: {
        ...bunCacheOff,
        PATH: noInstallPath,
        HOME: work,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: "pack-check",
      },
      stderr: "pipe",
    });
    expect({ exit: help.exitCode, stderr: help.stderr.toString() }).toEqual({
      exit: 0,
      stderr: "",
    });
    expect(help.stdout.toString()).toStartWith("Usage: dispatch ");
  });

  test("the notices name every third-party package the dispatch bundle inlines", () => {
    const notices = readFileSync(path.join(unpacked, "dist/THIRD_PARTY_NOTICES"), "utf8");
    const listed = new Set(
      notices.split("\n").flatMap((line) => {
        const name = /^((?:@[^/\s]+\/)?[^@\s/]+)@\d/.exec(line)?.[1];
        return name === undefined ? [] : [name];
      })
    );
    const inlined = (bundle: string) =>
      new Set(
        [
          ...readFileSync(path.join(unpacked, bundle), "utf8").matchAll(
            /^\/\/ \S*node_modules\/((?:@[^/]+\/)?[^/]+)\//gm
          ),
        ].map((match) => match[1] as string)
      );
    const dispatch = inlined("dist/dispatch.js");
    expect(dispatch.size).toBeGreaterThan(0);
    for (const bundle of ["dist/dispatch.js", "dist/extension.js"]) {
      expect({
        bundle,
        unlisted: [...inlined(bundle)].filter((name) => !listed.has(name)),
      }).toEqual({ bundle, unlisted: [] });
    }
  });
});
