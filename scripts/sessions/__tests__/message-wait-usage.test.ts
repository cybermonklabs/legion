import { expect, test } from "bun:test";
import { join } from "node:path";

/**
 * message-wait.ts refusing a command line before it reads any store. The surface is the command a
 * reader runs, spawned, read by its stdout, stderr and exit code: nothing of the script is
 * imported. A refused run opens no connection, so this file needs no database and no server.
 */

const SCRIPT = join(import.meta.dir, "..", "message-wait.ts");

// The store's URL comes only from the file --dsn-file names, so a run given none reads no file
// and opens no connection: it prints nothing and refuses with one line that says what that file
// must hold. It needs no database.
test("a run without --dsn-file is refused, and says the route it needs", async () => {
  const child = Bun.spawn(["bun", SCRIPT, "--since", "24h"], { stdout: "pipe", stderr: "pipe" });
  const [stdout, failures, exited] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ exited, stdout }).toEqual({ exited: 2, stdout: "" });
  expect(failures.trimEnd().split("\n")).toHaveLength(1);
  expect(failures).toContain("--dsn-file");
  expect(failures).toContain("read-only route");
});
