import { beforeAll, expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { packUpstream } from "../scripts/build-upstream-tarball";

const MTIME = "2026-10-17T22:41:59Z";
const MODULES = ["lib", "editor/plugins/marks"];
const MEMBERS = [
  "package/LICENSE",
  "package/package.json",
  "package/src/editor/plugins/marks.ts",
  "package/src/editor/plugins/weight.ts",
  "package/src/lib.ts",
  "package/types/editor/plugins/marks.d.ts",
  "package/types/editor/plugins/weight.d.ts",
  "package/types/lib.d.ts",
];

const workDir = temporaryDirectory("proof-sdk-pack-test");
const sourceDir = join(workDir, "source");
const first = join(workDir, "first.tgz");
const second = join(workDir, "second.tgz");

beforeAll(() => {
  mkdirSync(join(sourceDir, "src", "editor", "plugins"), { recursive: true });
  writeFileSync(join(sourceDir, "src", "lib.ts"), "export const lib = 1;\n");
  writeFileSync(
    join(sourceDir, "src", "editor", "plugins", "marks.ts"),
    'import { weight } from "./weight";\nexport const marks = weight * 2;\n'
  );
  writeFileSync(
    join(sourceDir, "src", "editor", "plugins", "weight.ts"),
    "export const weight: number = 2;\n"
  );
  writeFileSync(join(sourceDir, "package.json"), '{ "name": "proof-sdk", "version": "0.1.0" }\n');
  writeFileSync(join(sourceDir, "LICENSE"), "MIT\n");
  writeFileSync(join(sourceDir, "tsconfig.json"), '{ "compilerOptions": {} }\n');
  for (const name of [
    "src/lib.ts",
    "src/editor/plugins/marks.ts",
    "src/editor/plugins/weight.ts",
    "package.json",
    "LICENSE",
  ]) {
    chmodSync(join(sourceDir, name), 0o600);
  }
  packUpstream({ sourceDir, mtime: MTIME, outputPath: first, modules: MODULES });
  packUpstream({ sourceDir, mtime: MTIME, outputPath: second, modules: MODULES });
});

function listing(archive: string): string[] {
  const result = spawnSync(
    "tar",
    ["--list", "--verbose", "--utc", "--numeric-owner", "--file", archive],
    { encoding: "utf8" }
  );
  expect(result.status).toBe(0);
  return result.stdout.trimEnd().split("\n");
}

function member(archive: string, name: string): string {
  const result = spawnSync("tar", ["--extract", "-O", "--file", archive, name], {
    encoding: "utf8",
  });
  expect(result.status).toBe(0);
  return result.stdout;
}

function modeOf(archive: string, member: string): string {
  const line = listing(archive).find((entry) => entry.endsWith(` ${member}`));
  if (line === undefined) throw new Error(`${archive} holds no ${member}`);
  return line.split(/\s+/)[0];
}

test("two runs over one source tree write the same bytes", () => {
  expect(readFileSync(second)).toEqual(readFileSync(first));
});

test("the archive holds the sources and their declarations under package/, in sorted order", () => {
  expect(listing(first).map((line) => line.split(" ").pop())).toEqual(MEMBERS);
});

test("packUpstream writes package/types/** and a sorted package/package.json exports map with types before runtime", () => {
  const manifest = JSON.parse(member(first, "package/package.json"));
  expect(manifest.name).toBe("proof-sdk");
  expect(manifest.version).toBe("0.1.0");
  expect(Object.keys(manifest.exports)).toEqual(["./src/editor/plugins/marks", "./src/lib"]);
  for (const entry of Object.values(manifest.exports)) {
    expect(Object.keys(entry as object)).toEqual(["types", "bun", "default"]);
  }
  expect(manifest.exports["./src/editor/plugins/marks"]).toEqual({
    types: "./types/editor/plugins/marks.d.ts",
    bun: "./src/editor/plugins/marks.ts",
    default: "./src/editor/plugins/marks.ts",
  });
  expect(member(first, "package/types/editor/plugins/marks.d.ts")).toContain(
    "export declare const marks: number;"
  );
  expect(member(first, "package/types/lib.d.ts")).toContain("export declare const lib = 1;");
});

test("a file beside src/, package.json and LICENSE stays out of the archive", () => {
  expect(listing(first).join("\n")).not.toContain("tsconfig.json");
});

test("every member carries the given mtime and is owned by 0:0", () => {
  for (const line of listing(first)) {
    const [, owner, , date, time] = line.split(/\s+/);
    expect(owner).toBe("0/0");
    expect(`${date}T${time}`).toBe("2026-10-17T22:41");
  }
});

test("the gzip header carries no timestamp", () => {
  expect(Array.from(readFileSync(first).subarray(4, 8))).toEqual([0, 0, 0, 0]);
});

test("one source tree at 0644 and the same tree at 0600 write the same bytes", () => {
  const modeDir = join(workDir, "modes");
  mkdirSync(join(modeDir, "src"), { recursive: true });
  writeFileSync(join(modeDir, "src", "lib.ts"), "export const lib = 1;\n");
  writeFileSync(join(modeDir, "package.json"), '{ "name": "proof-sdk" }\n');
  writeFileSync(join(modeDir, "LICENSE"), "MIT\n");
  const files = [
    join(modeDir, "src", "lib.ts"),
    join(modeDir, "package.json"),
    join(modeDir, "LICENSE"),
  ];

  const readableByAll = join(workDir, "readable-by-all.tgz");
  for (const file of files) {
    chmodSync(file, 0o644);
  }
  packUpstream({ sourceDir: modeDir, mtime: MTIME, outputPath: readableByAll, modules: ["lib"] });

  const readableByOwner = join(workDir, "readable-by-owner.tgz");
  for (const file of files) {
    chmodSync(file, 0o600);
  }
  packUpstream({ sourceDir: modeDir, mtime: MTIME, outputPath: readableByOwner, modules: ["lib"] });

  expect(readFileSync(readableByOwner)).toEqual(readFileSync(readableByAll));
});

test("every member is recorded as -rw-r--r--, whatever its mode on disk", () => {
  for (const line of listing(first)) {
    expect(line.split(/\s+/)[0]).toBe("-rw-r--r--");
  }
});

test("an executable at 0755 and at 0700 write the same bytes, recorded -rwxr-xr-x", () => {
  const executableDir = join(workDir, "executable");
  mkdirSync(join(executableDir, "src"), { recursive: true });
  const script = join(executableDir, "src", "cli.ts");
  writeFileSync(script, "#!/usr/bin/env bun\nexport const cli = 3;\n");
  writeFileSync(join(executableDir, "src", "lib.ts"), "export const lib = 1;\n");
  writeFileSync(join(executableDir, "package.json"), '{ "name": "proof-sdk" }\n');
  writeFileSync(join(executableDir, "LICENSE"), "MIT\n");
  for (const name of ["src/lib.ts", "package.json", "LICENSE"]) {
    chmodSync(join(executableDir, name), 0o644);
  }

  const executableByAll = join(workDir, "executable-by-all.tgz");
  chmodSync(script, 0o755);
  packUpstream({
    sourceDir: executableDir,
    mtime: MTIME,
    outputPath: executableByAll,
    modules: ["lib"],
  });

  const executableByOwner = join(workDir, "executable-by-owner.tgz");
  chmodSync(script, 0o700);
  packUpstream({
    sourceDir: executableDir,
    mtime: MTIME,
    outputPath: executableByOwner,
    modules: ["lib"],
  });

  expect(readFileSync(executableByOwner)).toEqual(readFileSync(executableByAll));
  expect(modeOf(executableByOwner, "package/src/cli.ts")).toBe("-rwxr-xr-x");
});
