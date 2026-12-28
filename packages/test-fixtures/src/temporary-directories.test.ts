import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { spawnWithinAsync } from "./row-clock";
import { temporaryDirectories } from "./temporary-directories";

const fixture = join(import.meta.dir, "../test/temporary-directories-fixture.ts");
const make = temporaryDirectories("cleanup-test");

for (const [mode, expected, diagnostic] of [
  ["normal", 0, "3 pass"],
  ["omit", 1, "(fail) sees a freshly allocated directory after the first removal"],
  ["stop", 1, "the file's limit of 6500 ms left it"],
  ["die", 1, "exited 137"],
  ["recreate", 1, "exists again after its row's afterEach removed it"],
] as const) {
  test(`temporary directory removal: ${mode}`, async () => {
    const root = make();
    const outside = join(root, "outside");
    mkdirSync(outside);
    writeFileSync(join(outside, "keep"), "keep");
    chmodSync(outside, 0o500);
    const result = await spawnWithinAsync(
      { part: `the ${mode} cleanup fixture`, boundMs: 15_000 },
      [process.execPath, "test", fixture],
      { env: { ...process.env, TMPDIR: root, CLEANUP_CONTROL: mode, CLEANUP_OUTSIDE: outside } }
    );
    expect(result.stderr).toContain(mode === "omit" ? "2 pass" : "3 pass");
    expect(result.stderr).toContain(
      mode === "normal" ? "0 fail" : mode === "omit" ? "2 fail" : "1 fail"
    );
    expect(result.exitCode, result.stderr).toBe(expected);
    expect(result.stderr).toContain(diagnostic);
    expect(readdirSync(root)).toEqual(["outside"]);
  }, 20_000);
}
