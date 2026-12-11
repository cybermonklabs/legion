import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { witnessClosure } from "./witness-closure";

const directories = temporaryDirectories("witness-closure");
const entry = "packages/dispatch/e2e/concurrent-witness.future.e2e.ts";
const helper = "packages/dispatch/e2e/witness/main.ts";

function checkTrees(
  source: Record<string, string>,
  harness: Record<string, string> = source,
  overlay = [entry]
) {
  const src = directories("source");
  const expected = directories("harness");
  for (const [root, files] of [
    [src, source],
    [expected, harness],
  ] as const) {
    for (const [file, bytes] of Object.entries(files)) {
      mkdirSync(dirname(join(root, file)), { recursive: true });
      writeFileSync(join(root, file), bytes);
    }
  }
  return witnessClosure(src, Object.keys(harness), overlay, (file) =>
    readFileSync(join(expected, file))
  );
}

test("the overlay seeds every matching spec, unit test and testdata file, then follows their closure", () => {
  const unit = "packages/dispatch/e2e/__tests__/witness-future.test.ts";
  const files = {
    [entry]: 'import "./witness/main"; import "bun:test";',
    [unit]: 'export * from "../witness/unit";',
    [helper]: [
      'import "./dep";',
      'export * from "./dep";',
      'void import("./late");',
      'new URL("../testdata/url.json", import.meta.url);',
      'readFileSync("../testdata/read.json");',
      'new URL("../not-testdata", import.meta.url);',
    ].join("\n"),
    "packages/dispatch/e2e/witness/dep.tsx": 'import "./folder"; export const node = <div />;',
    "packages/dispatch/e2e/witness/folder/index.ts": 'import "../main";',
    "packages/dispatch/e2e/witness/late.mjs": "export const late = 1;",
    "packages/dispatch/e2e/witness/unit.js": "export const unit = 1;",
    "packages/dispatch/e2e/testdata/url.json": '{"url":true}',
    "packages/dispatch/e2e/testdata/read.json": '{"read":true}',
    "packages/envoy/internal/dispatch/pmdoc/testdata/overlay.json": '{"overlay":true}',
  };
  const unselected = "packages/dispatch/e2e/concurrent-witness.e2e.ts";
  const trees = { ...files, [unselected]: 'import "./not-an-overlay-entry";' };
  const result = checkTrees(trees, trees, [
    entry,
    unit,
    "packages/envoy/internal/dispatch/pmdoc/testdata/overlay.json",
  ]);
  expect(result).toEqual({ closure: Object.keys(files).sort(), failures: [] });
});

test("a closure file that differs from the harness fails", () => {
  const harness = { [entry]: 'import "./witness/main";', [helper]: "export const n = 1;" };
  const result = checkTrees({ ...harness, [helper]: "export const n = 2;" }, harness);
  expect(result.closure).toEqual([entry, helper].sort());
  expect(result.failures).toEqual([
    `${helper}: differs from the harness commit and is not in the overlay list`,
  ]);
});

test("a closure file the harness lacks fails", () => {
  const harness = { [entry]: 'import "./witness/main";' };
  const result = checkTrees({ ...harness, [helper]: "export const n = 1;" }, harness);
  expect(result.closure).toEqual([entry, helper].sort());
  expect(result.failures).toEqual([`${helper}: the harness commit lacks this file`]);
});

test("an unresolved relative import fails", () => {
  const result = checkTrees({ [entry]: 'import "./not-present";' });
  expect(result).toEqual({
    closure: [entry],
    failures: [`${entry}: cannot resolve relative import ./not-present`],
  });
});

test("an unresolved literal relative testdata URL fails like an unresolved import", () => {
  const result = checkTrees({
    [entry]: 'new URL("./testdata/no-such-fixture.json", import.meta.url);',
  });
  expect(result).toEqual({
    closure: [entry],
    failures: [`${entry}: cannot resolve relative import ./testdata/no-such-fixture.json`],
  });
});

test("a script a closure file names by URL is walked, so its changed import outside the overlay fails", () => {
  const script = "packages/dispatch/e2e/witness/script.ts";
  const shared = "packages/dispatch/e2e/shared.ts";
  const harness = {
    [entry]: 'import "./witness/main";',
    [helper]: 'spawn("bun", [fileURLToPath(new URL("./script.ts", import.meta.url))]);',
    [script]: 'import "../shared";',
    [shared]: "export const n = 1;",
  };
  const result = checkTrees({ ...harness, [shared]: "export const n = 2;" }, harness);
  expect(result.closure).toEqual([entry, helper, script, shared].sort());
  expect(result.failures).toEqual([
    `${shared}: differs from the harness commit and is not in the overlay list`,
  ]);
});

test("a shell or Python script named by URL is compared unscanned, and an unresolved code URL fails", () => {
  const shell = "packages/dispatch/e2e/run.sh";
  const python = "packages/dispatch/e2e/keep.py";
  const result = checkTrees({
    [entry]: [
      'new URL("./run.sh", import.meta.url);',
      'new URL("./keep.py", import.meta.url);',
      'new URL("./missing.ts", import.meta.url);',
    ].join("\n"),
    [shell]: 'import "./not-scanned";',
    [python]: 'import "./not-scanned";',
  });
  expect(result).toEqual({
    closure: [entry, shell, python].sort(),
    failures: [`${entry}: cannot resolve relative import ./missing.ts`],
  });
});

test("a URL naming a directory, data outside testdata or a template literal's path is not followed", () => {
  const result = checkTrees({
    [entry]: [
      'new URL("..", import.meta.url);',
      'new URL("../../envoy", import.meta.url);',
      'new URL("../../../../", import.meta.url);',
      'new URL("../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url);',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: the scanned code's template literal
      "new URL(`./${name}.ts`, import.meta.url);",
    ].join("\n"),
  });
  expect(result).toEqual({ closure: [entry], failures: [] });
});

test("a source file missing from the closure still exposes its harness dependencies", () => {
  const source = { [entry]: 'import "./witness/main";' };
  const result = checkTrees(source, { ...source, [helper]: 'import "./missing-child";' });
  expect(result).toEqual({
    closure: [entry, helper].sort(),
    failures: [
      `${helper}: differs from the harness commit and is not in the overlay list`,
      `${helper}: cannot resolve relative import ./missing-child`,
    ].sort(),
  });
});
