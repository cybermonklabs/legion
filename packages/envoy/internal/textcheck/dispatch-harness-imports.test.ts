import { expect, test } from "bun:test";
import { join } from "node:path";

import {
  checkDispatchHarnessImports,
  scanDispatchHarnessImports,
} from "./dispatch-harness-imports";

const root = join(import.meta.dir, "../../../..");

test("no tracked file outside Dispatch imports its browser harness by relative path", async () => {
  expect(await scanDispatchHarnessImports(root)).toEqual([]);
}, 90_000);

test("harness import scan distinguishes module imports from examples and embedded code", () => {
  const harness = "packages/dispatch/e2e";
  const modulePath = `../../${harness}/tools/harness`;
  const declaration = `export * as tool from "${modulePath}";`;
  const rootRelative = `import("./${harness}/tools/harness")`;
  const rows = [
    ["scripts/e2e/escape.ts", declaration, [modulePath]],
    ["scripts/e2e/escape.mdx", declaration, [modulePath]],
    ["scripts/e2e/example.mdx", `\`\`\`ts\n${declaration}\n\`\`\``, []],
    ["scripts/e2e/example.md", declaration, []],
    ["scripts/e2e/binary", `\0${declaration}`, []],
    ["scripts/e2e/embedded.sh", `bun -e '${rootRelative}'`, [`./${harness}/tools/harness`]],
    ["scripts/e2e/module.ts", rootRelative, []],
    ["scripts/e2e/other.ts", `import "${modulePath.replace("/e2e/", "/e2e-other/")}";`, []],
    ["packages/dispatch/web/src/inside.ts", 'import "../../e2e/tools/harness";', []],
  ] as const;
  for (const [path, text, expected] of rows) {
    expect(
      checkDispatchHarnessImports(path, Buffer.from(text)).map((hit) => hit.specifier),
      path
    ).toEqual(expected);
  }
});
