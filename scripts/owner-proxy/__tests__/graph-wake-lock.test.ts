import { beforeEach, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { withWakeLock } from "../../../skills/owner-proxy/scripts/kinds/graph-items/wake-lock.ts";

const scratch = temporaryDirectories("graph-wake-lock");
let state: string;
beforeEach(() => {
  state = scratch();
});

test("a second wake on the same state directory is refused while the first runs", async () => {
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const first = withWakeLock(state, async () => {
    entered.resolve();
    await release.promise;
    return "first";
  });
  await entered.promise;
  let ran = false;
  try {
    const second = await withWakeLock(state, async () => {
      ran = true;
    });
    expect(second).toEqual({ held: false });
    expect(ran).toBe(false);
  } finally {
    release.resolve();
  }
  expect(await first).toEqual({ held: true, value: "first" });
  expect(await withWakeLock(state, async () => "third")).toEqual({ held: true, value: "third" });
});

test("a wake's lock is exclusive across processes and released when its holder dies", async () => {
  const child = Bun.spawn({
    cmd: [
      process.execPath,
      "-e",
      'import { Database } from "bun:sqlite"; const db = new Database(process.argv[1]); db.exec("BEGIN EXCLUSIVE"); console.log("locked"); await Bun.stdin.text();',
      join(state, "wake.sqlite"),
    ],
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  const reader = child.stdout.getReader();
  try {
    const started = await reader.read();
    expect(new TextDecoder().decode(started.value)).toContain("locked");
    expect(await withWakeLock(state, async () => "refused")).toEqual({ held: false });
    child.kill("SIGKILL");
    await child.exited;
    expect(await withWakeLock(state, async () => "after")).toEqual({ held: true, value: "after" });
  } finally {
    child.kill("SIGKILL");
    await child.exited;
    await reader.cancel();
  }
});
