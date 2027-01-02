import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync } from "node:fs";
import * as path from "node:path";
import {
  brokenSkillLinks,
  files,
  misnamedSkills,
  oversizedFiles,
  skillLinks,
} from "@legion/pi-shared/test/skills-guard";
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
  });

  const entry = (name: string) => listing.find((line) => line.endsWith(` package/${name}`));

  test("ships the extension bundle and its notices, none writable by group or others, and no TypeScript dispatch: no dist/dispatch.js and no bin/ until the release's carry adds the launcher", () => {
    for (const shipped of ["dist/extension.js", "dist/THIRD_PARTY_NOTICES"]) {
      expect({ shipped, entry: entry(shipped)?.slice(0, 11) }).toEqual({
        shipped,
        entry: "-rw-r--r-- ",
      });
    }
    expect(listing.filter((line) => /^.{5}w|^.{8}w/.test(line))).toEqual([]);
    expect(listing.filter((line) => / package\/(bin\/|dist\/dispatch\.js$)/.test(line))).toEqual([]);
    expect(existsSync(path.join(unpacked, "bin"))).toBe(false);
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

  test("the notices name every third-party package the extension bundle inlines", () => {
    const notices = readFileSync(path.join(unpacked, "dist/THIRD_PARTY_NOTICES"), "utf8");
    const listed = new Set(
      notices.split("\n").flatMap((line) => {
        const name = /^((?:@[^/\s]+\/)?[^@\s/]+)@\d/.exec(line)?.[1];
        return name === undefined ? [] : [name];
      })
    );
    const inlined = [
      ...readFileSync(path.join(unpacked, "dist/extension.js"), "utf8").matchAll(
        /^\/\/ \S*node_modules\/((?:@[^/]+\/)?[^/]+)\//gm
      ),
    ].map((match) => match[1] as string);
    expect(inlined.filter((name) => !listed.has(name))).toEqual([]);
  });
});
