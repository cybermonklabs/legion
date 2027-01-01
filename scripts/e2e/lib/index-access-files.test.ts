import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

test("the index-access check holds each file of this directory that envoy-client's type check reads", () => {
  const reads = readFileSync("packages/envoy-client/typecheck_script_reads", "utf8")
    .split("\n")
    .filter((label) => label !== "")
    .map((label) => label.replace(/^\/\/scripts\/e2e\/lib:/, ""));
  expect(reads.length).toBeGreaterThan(0);
  const config: { files?: string[] } = JSON.parse(
    readFileSync("scripts/e2e/lib/tsconfig.index-access.json", "utf8")
  );
  expect(reads.filter((name) => !config.files?.includes(name))).toEqual([]);
});
