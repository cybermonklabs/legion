import { dlopen, read } from "bun:ffi";
import { constants } from "node:os";
import { getSystemErrorName } from "node:util";
import { checkWakeDeadline, remainingWakeMs, wakeDeadlineSignal } from "./wake-deadline.ts";

const { symbols: libc } = dlopen("libc.so.6", {
  flock: { args: ["i32", "i32"], returns: "i32" },
  __errno_location: { args: [], returns: "ptr" },
});

const LOCK_EX = 2;
const LOCK_NB = 4;
const LOCK_BUSY = 75;

export async function acquireExclusiveFlock(fd: number, waitMs: number): Promise<boolean> {
  checkWakeDeadline();
  const end = performance.now() + waitMs;
  if (libc.flock(fd, LOCK_EX | LOCK_NB) === 0) return true;
  const location = libc.__errno_location();
  if (location === null) throw new Error("flock failed without an errno address");
  const errno = read.i32(location);
  if (errno !== constants.errno.EWOULDBLOCK && errno !== constants.errno.EINTR) {
    throw new Error(`flock failed: ${getSystemErrorName(-errno)}`);
  }

  const remaining = Math.min(end - performance.now(), remainingWakeMs());
  checkWakeDeadline();
  if (!(remaining > 0)) return false;
  const args = ["flock", "--exclusive", "--conflict-exit-code", String(LOCK_BUSY)];
  if (Number.isFinite(remaining)) args.push("--timeout", String(remaining / 1_000));
  const child = Bun.spawn([...args, "0"], {
    env: { ...process.env, LC_ALL: "C" },
    stdin: fd,
    stdout: "ignore",
    stderr: "pipe",
    signal: wakeDeadlineSignal(),
  });
  const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
  checkWakeDeadline();
  if (status === 0) return true;
  if (status === LOCK_BUSY) return false;
  throw new Error(`flock failed with status ${status}: ${stderr.trim()}`);
}
