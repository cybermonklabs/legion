import { expect, spyOn, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { type FileHandle, mkdtemp, open, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { acquireExclusiveFlock } from "../../../skills/owner-proxy/scripts/lib/file-flock.ts";
import { withLedgerLocationLock } from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import {
  checkWakeDeadline,
  WakeDeadlineExceeded,
  withWakeDeadline,
} from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";
import { privateJudgeEnvironment } from "./fixtures/private-judge-environment.ts";

async function heldLock(
  run: (path: string, holder: FileHandle, contender: FileHandle) => Promise<void>
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-flock-"));
  const path = join(directory, "lock");
  try {
    await using holder = await open(path, "a");
    await using contender = await open(path, "a");
    const lock = Bun.spawn(["flock", "--exclusive", "--nonblock", "0"], { stdin: holder.fd });
    expect(await lock.exited).toBe(0);
    await run(path, holder, contender);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

function probeLock(path: string): Promise<number> {
  return Bun.spawn(["flock", "--exclusive", "--nonblock", path, "true"]).exited;
}

test("shared ledger location readers launch no helpers and keep out an exclusive writer", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-location-lock-"));
  const config = join(directory, "owner-proxy.yaml");
  const path = `${config}.ledger-location.lock`;
  try {
    using spawn = spyOn(Bun, "spawn");
    await withLedgerLocationLock(config, false, async () => {
      await withLedgerLocationLock(config, false, async () => {
        expect(spawn).not.toHaveBeenCalled();
        expect(await probeLock(path)).toBe(1);
      });
      expect(await probeLock(path)).toBe(1);
    });
    expect(await probeLock(path)).toBe(0);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test("a file lock waiter acquires the lock when its holder releases it", async () => {
  await heldLock(async (path, holder, contender) => {
    expect(await acquireExclusiveFlock(contender.fd, 0)).toBe(false);
    const waiting = acquireExclusiveFlock(contender.fd, 60_000);
    await holder.close();
    expect(await waiting).toBe(true);
    expect(await probeLock(path)).toBe(1);
    await contender.close();
    expect(await probeLock(path)).toBe(0);
  });
});

test("a failed fast-path lock lets the process fallback diagnose an invalid descriptor", async () => {
  using spawn = spyOn(Bun, "spawn");
  await expect(acquireExclusiveFlock(1 << 29, 10)).rejects.toBeInstanceOf(Error);
  expect(spawn).toHaveBeenCalledTimes(1);
});

test("the wake deadline cancels a file lock waiter before it can acquire", async () => {
  await heldLock(async (path, holder, contender) => {
    expect(await probeLock(path)).toBe(1);
    let now = 0;
    let waiting: Promise<unknown> | undefined;
    await expect(
      withWakeDeadline({ deadlineMs: 60_000, monotonicNow: () => now }, async () => {
        waiting = acquireExclusiveFlock(contender.fd, 60_000).catch((error: unknown) => error);
        now = 60_000;
        checkWakeDeadline();
      })
    ).rejects.toBeInstanceOf(WakeDeadlineExceeded);
    expect(await waiting).toBeInstanceOf(WakeDeadlineExceeded);
    await holder.close();
    expect(await probeLock(path)).toBe(0);
  });
});

test("the judge's process owns the lock until it dies", async () => {
  const root = await mkdtemp(join(tmpdir(), "owner-proxy-judge-lock-"));
  try {
    const session = randomUUID();
    const judgeProcess = join(
      import.meta.dir,
      "../../../skills/owner-proxy/scripts/lib/judge-process.ts"
    );
    const child = Bun.spawn(
      [
        process.execPath,
        "-e",
        `
        import { mkdir, readdir, readlink, realpath } from "node:fs/promises";
        import { join } from "node:path";
        import { judgeDirectory, launchJudge } from ${JSON.stringify(judgeProcess)};
        const session = ${JSON.stringify(session)};
        const dir = judgeDirectory(session);
        const lock = join(dir, "process.lock");
        await mkdir(dir, { recursive: true, mode: 0o700 });
        const fifo = Bun.spawnSync(["mkfifo", join(dir, "job.json")]);
        if (fifo.exitCode !== 0) throw new Error("Could not block the judge's first read");
        const spawn = Bun.spawn;
        const commands = [];
        Bun.spawn = (...args) => {
          commands.push(args[0]);
          return spawn(...args);
        };
        const probe = ["flock", "-n", lock, "true"];
        const judge = await launchJudge(session, false);
        let held;
        let workerHasLock;
        try {
          held = await spawn(probe).exited;
          const descriptors = "/proc/" + judge.pid + "/fd";
          const names = await readdir(descriptors).catch((error) => {
            if (error.code !== "ENOENT") throw error;
            return [];
          });
          const targets = await Promise.all(names.map((name) =>
            readlink(join(descriptors, name)).catch((error) => {
              if (error.code !== "ENOENT") throw error;
            })
          ));
          workerHasLock = targets.includes(await realpath(lock));
        } finally {
          try {
            process.kill(judge.pid, "SIGKILL");
          } catch (error) {
            if (error.code !== "ESRCH") throw error;
          }
          await judge.completion;
        }
        console.log(JSON.stringify({
          commands,
          held,
          released: await spawn(probe).exited,
          session: judge.session,
          workerHasLock,
        }));
      `,
      ],
      { env: privateJudgeEnvironment(root), stderr: "pipe", stdout: "pipe" }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(JSON.parse(stdout)).toEqual({
      commands: [[process.execPath, expect.stringMatching(/\/judge-run\.ts$/), session]],
      held: 1,
      released: 0,
      session,
      workerHasLock: true,
    });
  } finally {
    await rm(root, { recursive: true, force: true });
  }
});
