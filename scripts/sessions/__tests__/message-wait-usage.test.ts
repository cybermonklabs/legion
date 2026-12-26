import { expect, test } from "bun:test";
import { join } from "node:path";

const SCRIPT = join(import.meta.dir, "..", "message-wait.ts");

test("a run without --dsn-file is refused, and says what that file must hold", async () => {
  const child = Bun.spawn(["bun", SCRIPT, "--since", "24h"], { stdout: "pipe", stderr: "pipe" });
  const [stdout, failures, exited] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ exited, stdout }).toEqual({ exited: 2, stdout: "" });
  expect(failures.trimEnd().split("\n")).toHaveLength(1);
  expect(failures).toContain("--dsn-file");
  expect(failures).toContain("connection URL");
});
