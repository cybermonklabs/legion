import { expect, test } from "bun:test";
import { join } from "node:path";

test("the constructs of this package keep micromark's rules for tokens, which its development build checks", async () => {
  const child = Bun.spawn(
    [
      process.execPath,
      "test",
      "--conditions=development",
      "--timeout",
      "47000",
      "--preload",
      "@legion/test-fixtures/row-deadline",
      "--test-name-pattern",
      "the headless engine reads what the server stores|a footnote inside a footnote",
      "./tests/reads-as-the-server.test.ts",
      "./tests/footnote-definition.test.ts",
    ],
    { cwd: join(import.meta.dir, ".."), stderr: "pipe", stdout: "pipe" }
  );
  const [out, err, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ exit, failed: err.match(/^\(fail\).*$/gm) ?? [] }, `${out}\n${err}`).toEqual({
    exit: 0,
    failed: [],
  });
  expect(err).toMatch(/^ *[1-9]\d* pass$/m);
});
