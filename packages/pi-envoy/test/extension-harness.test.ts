import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { BUN_START_MS } from "@legion/test-fixtures/process-bounds";
import { ROW_MARGIN_MS, spawnWithinAsync } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const ROWS_FILE = join(import.meta.dir, "count-loopback-dials-rows.ts");
const reports = temporaryDirectories("count-loopback-dials-");

test(
  "countLoopbackDials is undone before a file afterEach that throws, and two calls in one row last call first, each leaving the next row the connect it had and no port held",
  async () => {
    const report = join(reports(), "junit.xml");
    const { exitCode, stderr } = await spawnWithinAsync(
      { part: `the bun test of ${ROWS_FILE}`, boundMs: BUN_START_MS },
      [process.execPath, "test", ROWS_FILE, "--reporter=junit", `--reporter-outfile=${report}`],
      { cwd: join(import.meta.dir, ".."), env: { ...process.env, ...bunCacheOff } }
    );
    if (!existsSync(report)) throw new Error(`no junit report; exit ${exitCode}:\n${stderr}`);
    const junit = readFileSync(report, "utf8");
    const testcase =
      /<testcase name="([^"]*)"[^>]*?(\/>|>\s*<(skipped|failure)\b(?:[^>]*?message="([^"]*)")?)/g;
    const rows: Record<string, string> = {};
    for (const [, name = "", end, element, message] of junit.matchAll(testcase)) {
      rows[name] = end === "/>" ? "pass" : element === "skipped" ? "skip" : `fail: ${message}`;
    }
    expect({ exitCode, rows }).toEqual({
      exitCode: 1,
      rows: {
        "counts dials": expect.stringContaining("the file afterEach threw"),
        "leaves the next row the connect of node:net and no port held": "pass",
        "count dials": "pass",
        "leave the next row the connect of node:net and no port held": "pass",
      },
    });
  },
  BUN_START_MS + ROW_MARGIN_MS
);
