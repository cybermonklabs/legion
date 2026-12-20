/**
 * The live-write rule (`scripts/check-live-writes.ts`, `bun run check:live-writes`) over
 * `tests/fixtures/live-writes/`, whose one Yjs write, a `Y.applyUpdate` on a page's live document,
 * the fixture's own registry does not name. The rows that pass another registry write it to a
 * directory of their own, so the fixture's sources are the same in every row.
 */

import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { LiveWrite } from "../src/live-writes";

// Resolved from this file, never from `process.cwd()`: CI may run the suite from anywhere.
const packageDir = join(import.meta.dir, "..");
const FIXTURE = "tests/fixtures/live-writes";
const scratch = temporaryDirectories("check-live-writes");

/** The fixture's one write, as an entry of a registry would name it. */
const SITE: LiveWrite = {
  file: "live-document.ts",
  declaration: "applyToLiveDocument",
  form: "Y.applyUpdate",
  target: "doc",
  origin: "",
  sites: 1,
  kind: "judged",
  hook: "the fixture's own",
};

/** Runs the rule over the fixture with `args` after it, answering its exit status and output. */
function check(...args: string[]): { status: number | null; output: string } {
  const result = spawnSync(process.execPath, ["run", "check:live-writes", FIXTURE, ...args], {
    cwd: packageDir,
    encoding: "utf8",
  });
  return { status: result.status, output: `${result.stdout}${result.stderr}` };
}

/** A registry of `entries` in a directory of its own, answering its path. */
function registry(entries: readonly LiveWrite[]): string {
  const path = join(scratch(), "live-writes.ts");
  writeFileSync(path, `export const LIVE_WRITES = ${JSON.stringify(entries, null, 2)};\n`);
  return path;
}

test("the rule refuses the fixture's Y.applyUpdate on a live document, which its registry does not name, naming the file, the declaration and the form", () => {
  const { output, status } = check();
  expect({ output, status }).toMatchObject({ status: 1 });
  expect(output).toMatch(
    /^tests\/fixtures\/live-writes\/live-document\.ts:5:\d+ live-writes: applyToLiveDocument writes Y\.applyUpdate on doc\b/m
  );
});

test("an entry with the site's key and count passes the fixture", () => {
  const { output, status } = check(registry([SITE]));
  expect({ output, status }).toMatchObject({ status: 0 });
});

test("an entry whose count is not the number of sites the rule finds is refused", () => {
  const { output, status } = check(registry([{ ...SITE, sites: 2 }]));
  expect({ output, status }).toMatchObject({ status: 1 });
  expect(output).toMatch(
    /live-document\.ts#applyToLiveDocument .*registers 2 sites, and 1 was found/
  );
});

test("an entry that names no site is refused", () => {
  const { output, status } = check(registry([SITE, { ...SITE, declaration: "gone" }]));
  expect({ output, status }).toMatchObject({ status: 1 });
  expect(output).toMatch(/live-document\.ts#gone Y\.applyUpdate on doc.* names no site/);
});
