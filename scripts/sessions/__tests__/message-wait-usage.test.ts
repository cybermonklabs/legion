import { afterAll, expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

/**
 * message-wait.ts refusing a command line before it reads any file or store. The surface is the
 * command a reader runs, spawned, read by its stdout, stderr and exit code: nothing of the script
 * is imported. A refused run reads no file and opens no connection, so this file needs no
 * database and no server.
 */

const SCRIPT = join(import.meta.dir, "..", "message-wait.ts");

const scratch = await mkdtemp(join(tmpdir(), "message-wait-usage-"));
afterAll(async () => {
  await rm(scratch, { recursive: true, force: true });
});

test("a run without --dsn-file is refused, and reads no file an old variable names", async () => {
  const urlFile = join(scratch, "session-store.url");
  await writeFile(urlFile, "postgres://reader:x@127.0.0.1:1/legion_sessions\n");
  // Built from parts so that no file of the repository names the removed variable. A fallback to
  // it, put back, would read this file and fail with a connection error instead of the refusal.
  const removed = ["SESSION", "READER", "DSN", "FILE"].join("_");
  const child = Bun.spawn(["bun", SCRIPT, "--since", "24h"], {
    env: { ...process.env, [removed]: urlFile },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, failures, exited] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  expect({ exited, stdout }).toEqual({ exited: 2, stdout: "" });
  expect(failures.trimEnd().split("\n")).toHaveLength(1);
  expect(failures).toContain("--dsn-file");
  expect(failures).toContain("connection URL");
  expect(failures).not.toContain("could not be read");
});
