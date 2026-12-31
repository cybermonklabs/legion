import { afterEach, beforeEach, expect, test } from "bun:test";
import { copyFile, mkdir, mkdtemp, readdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const targets = {
  "linux/amd64": "ubuntu-24.04",
  "linux/arm64": "ubuntu-24.04-arm",
  "darwin/amd64": "macos-15-intel",
  "darwin/arm64": "macos-15",
};
const envoy = {
  package: "fixture/envoy",
  stamp: "fixture.tag",
  plugins: ["codex-envoy", "future-plugin"],
  floating: true,
};
const dispatch = {
  package: "fixture/dispatch",
  stamp: "fixture.tag",
  plugins: ["future-plugin", "future-dispatch-plugin"],
  floating: true,
};
const version = "1.2.3";
const expectedDeps = {
  "@sjawhar/legion-cli-linux-x64": version,
  "@sjawhar/legion-cli-linux-arm64": version,
  "@sjawhar/legion-cli-darwin-x64": version,
  "@sjawhar/legion-cli-darwin-arm64": version,
};
let scratch: string;
let fixture: string;
let script: string;
let manifest: string;

beforeEach(async () => {
  scratch = await mkdtemp(join(tmpdir(), "legion-cli-carry-"));
  fixture = join(scratch, "package");
  const sources = join(scratch, "packages", "legion-cli");
  script = join(sources, "carry.ts");
  manifest = join(fixture, "package.json");
  await mkdir(fixture);
  await mkdir(sources, { recursive: true });
  await mkdir(join(scratch, ".github"));
  await writeFile(manifest, '{"name":"fixture","files":["bin/**"]}\n');
});

afterEach(async () => {
  await rm(scratch, { recursive: true, force: true });
});

async function carry(binaries: Record<string, typeof envoy>, plugin: string, ...flags: string[]) {
  await writeFile(
    join(scratch, ".github", "legion-cli.json"),
    JSON.stringify({ binaries, targets })
  );
  await copyFile(join(import.meta.dir, "carry.ts"), script);
  await copyFile(
    join(import.meta.dir, "launcher.js"),
    join(scratch, "packages", "legion-cli", "launcher.js")
  );
  const result = Bun.spawnSync([process.execPath, script, plugin, fixture, ...flags], {
    cwd: fixture,
    env: { ...process.env, GITHUB_REPOSITORY: "example/fixture" },
  });
  return { code: result.exitCode, stderr: result.stderr.toString() };
}

const success = { code: 0, stderr: "" };

test.each([
  { name: "empty list", binaries: {} },
  { name: "unnamed plugin", binaries: { envoy, dispatch } },
])("leaves the destination byte for byte for an $name", async ({ binaries }) => {
  const original = await readFile(manifest, "utf8");
  expect(await carry(binaries, "unnamed-plugin", "--version", version)).toEqual(success);
  expect(await readdir(fixture)).toEqual(["package.json"]);
  expect(await readFile(manifest, "utf8")).toBe(original);
});

test("copies a regular 0755 launcher and adds an entry to an existing npm bin object", async () => {
  const files = ["bin/**"];
  await writeFile(manifest, JSON.stringify({ files, bin: { dispatch: "bin/dispatch" } }));
  expect(await carry({ envoy }, "codex-envoy")).toEqual(success);
  const launcher = join(fixture, "bin", "envoy");
  const info = await stat(launcher);
  expect(info.isFile()).toBe(true);
  expect(info.mode & 0o777).toBe(0o755);
  expect(await readFile(launcher)).toEqual(await readFile(join(import.meta.dir, "launcher.js")));
  expect(await readdir(join(fixture, "bin"))).toEqual(["envoy"]);
  expect(await Bun.file(manifest).json()).toEqual({
    files,
    bin: { dispatch: "bin/dispatch", envoy: "bin/envoy" },
  });
});

test("pins every target while preserving other optional dependencies and writes an empty asset map without sums", async () => {
  const files = ["bin"];
  await writeFile(manifest, JSON.stringify({ files, optionalDependencies: { other: "4.5.6" } }));
  expect(await carry({ envoy }, "codex-envoy", "--version", version)).toEqual(success);
  expect(await Bun.file(manifest).json()).toEqual({
    files,
    optionalDependencies: { other: "4.5.6", ...expectedDeps },
  });
  expect(await Bun.file(join(fixture, "bin", "legion-cli.json")).json()).toEqual({
    version,
    assets: {},
  });
});

test.each([
  { name: "a held command", binaries: { envoy: { ...envoy, floating: false } }, tag: "held" },
  { name: "one held command of two", binaries: { envoy, dispatch: { ...dispatch, floating: false } }, tag: "held" },
  { name: "floating commands only", binaries: { envoy, dispatch }, tag: undefined },
])("publishes under the npm dist-tag a plugin carrying $name asks for", async ({ binaries, tag }) => {
  await writeFile(manifest, JSON.stringify({ name: "fixture", publishConfig: { access: "public" } }));
  expect(await carry(binaries, "future-plugin")).toEqual(success);
  expect((await Bun.file(manifest).json()).publishConfig).toEqual(
    tag === undefined ? { access: "public" } : { access: "public", tag }
  );
});

test("writes each platform asset using the tarball checksum and ensures the stamp is packed", async () => {
  const sums = join(scratch, "SHA256SUMS");
  await writeFile(manifest, JSON.stringify({ files: ["dist", "bin/envoy"] }));
  await writeFile(
    sums,
    [
      `${"a".repeat(64)}  legion-cli-linux-amd64.tar.gz`,
      `${"b".repeat(64)}  legion-cli-linux-arm64.tar.gz`,
      `${"c".repeat(64)}  legion-cli-darwin-amd64.tar.gz`,
      `${"d".repeat(64)} *legion-cli-darwin-arm64.tar.gz`,
      `${"e".repeat(64)}  sjawhar-legion-cli-linux-x64-1.2.3.tgz`,
      "",
    ].join("\n")
  );
  const url = "https://github.com/example/fixture/releases/download/legion-cli-v1.2.3/";
  expect(await carry({ envoy }, "codex-envoy", "--version", version, "--sums", sums)).toEqual(
    success
  );
  expect(await Bun.file(manifest).json()).toEqual({
    files: ["dist", "bin/envoy", "bin/legion-cli.json"],
    optionalDependencies: expectedDeps,
  });
  expect(await Bun.file(join(fixture, "bin", "legion-cli.json")).json()).toEqual({
    version,
    assets: {
      "linux-x64": { url: `${url}legion-cli-linux-amd64.tar.gz`, sha256: "a".repeat(64) },
      "linux-arm64": { url: `${url}legion-cli-linux-arm64.tar.gz`, sha256: "b".repeat(64) },
      "darwin-x64": { url: `${url}legion-cli-darwin-amd64.tar.gz`, sha256: "c".repeat(64) },
      "darwin-arm64": { url: `${url}legion-cli-darwin-arm64.tar.gz`, sha256: "d".repeat(64) },
    },
  });
});

test("carries any number of listed commands for plugin names outside the repository", async () => {
  expect(await carry({ envoy, dispatch }, "future-plugin", "--version", version)).toEqual(success);
  expect((await readdir(join(fixture, "bin"))).sort()).toEqual([
    "dispatch",
    "envoy",
    "legion-cli.json",
  ]);
  const second = join(scratch, "second");
  await mkdir(second);
  await writeFile(join(second, "package.json"), "{}");
  const result = Bun.spawnSync([process.execPath, script, "future-dispatch-plugin", second], {
    cwd: second,
  });
  expect(result.exitCode).toBe(0);
  expect(await readdir(join(second, "bin"))).toEqual(["dispatch"]);
  expect(await Bun.file(manifest).json()).toEqual({
    name: "fixture",
    files: ["bin/**"],
    optionalDependencies: expectedDeps,
  });
});

test("rejects a provided checksum file missing a release asset before changing the destination", async () => {
  const sums = join(scratch, "SHA256SUMS");
  const original = await readFile(manifest, "utf8");
  await writeFile(sums, `${"f".repeat(64)}  unrelated.tgz\n`);
  const result = await carry({ envoy }, "codex-envoy", "--version", version, "--sums", sums);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("legion-cli-linux-amd64.tar.gz");
  expect(await readdir(fixture)).toEqual(["package.json"]);
  expect(await readFile(manifest, "utf8")).toBe(original);
});
