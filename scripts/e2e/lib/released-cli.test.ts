import { expect } from "bun:test";
import { existsSync, mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const { test } = hostGate({ programs: ["bash", "openssl", "tar"] });
const scratch = temporaryDirectories("released-cli-test");
const lib = join(import.meta.dir, "released-cli.sh");

function supplied(dir: string, archive: string) {
  const child = Bun.spawnSync([
    "bash",
    "-c",
    'set -eu; fail() { printf "%s\\n" "$*" >&2; exit 1; }; . "$1"; released_cli "$2" "$3"',
    "bash",
    lib,
    dir,
    archive,
  ]);
  return { exit: child.exitCode, stderr: child.stderr.toString() };
}

test("refuses a different archive before extracting its executable", () => {
  const work = scratch();
  const source = join(work, "source");
  const output = join(work, "output");
  mkdirSync(join(source, "package", "bin"), { recursive: true });
  mkdirSync(join(source, "package", "dist"));
  mkdirSync(output);
  writeFileSync(join(source, "package", "bin", "dispatch"), "#!/bin/sh\nexit 0\n", {
    mode: 0o755,
  });
  writeFileSync(join(source, "package", "dist", "dispatch.js"), "process.exit(0);\n");
  writeFileSync(
    join(source, "package", "package.json"),
    JSON.stringify({ name: "@sjawhar/pi-envoy", version: "21.115.0" })
  );
  const archive = join(work, "wrong.tgz");
  expect(Bun.spawnSync(["tar", "-czf", archive, "-C", source, "package"]).exitCode).toBe(0);
  const result = supplied(output, archive);
  expect(result).toMatchObject({ exit: 1 });
  expect(existsSync(join(output, "package"))).toBe(false);
  expect(readdirSync(output)).toEqual(["pi-envoy-21.115.0.tgz"]);
});

test("refuses a supplied path that cannot be copied", () => {
  const output = scratch();
  const result = supplied(output, join(output, "absent.tgz"));
  expect(result).toMatchObject({ exit: 1 });
  expect(readdirSync(output)).toEqual([]);
});
