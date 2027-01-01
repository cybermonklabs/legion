import { dlopen } from "bun:ffi";
import { checkWakeDeadline, remainingWakeMs, wakeDeadlineSignal } from "./wake-deadline.ts";

const { symbols: libc } = dlopen("libc.so.6", {
  flock: { args: ["i32", "i32"], returns: "i32" },
});

const LOCK_SH = 1;
const LOCK_EX = 2;
const LOCK_NB = 4;
const LOCK_BUSY = 75;

export function tryAcquireExclusiveFlock(fd: number): boolean {
  checkWakeDeadline();
  return libc.flock(fd, LOCK_EX | LOCK_NB) === 0;
}

export function acquireExclusiveFlock(fd: number, waitMs: number): Promise<boolean> {
  return acquireFlock(fd, waitMs, "exclusive");
}

export function acquireSharedFlock(fd: number, waitMs: number): Promise<boolean> {
  return acquireFlock(fd, waitMs, "shared");
}

async function acquireFlock(
  fd: number,
  waitMs: number,
  mode: "exclusive" | "shared"
): Promise<boolean> {
  checkWakeDeadline();
  const end = performance.now() + waitMs;
  const operation = mode === "exclusive" ? LOCK_EX : LOCK_SH;
  if (libc.flock(fd, operation | LOCK_NB) === 0) return true;
  const remaining = Math.min(end - performance.now(), remainingWakeMs());
  checkWakeDeadline();
  const args = ["flock", `--${mode}`, "--conflict-exit-code", String(LOCK_BUSY)];
  if (!(remaining > 0)) args.push("--nonblock");
  else if (Number.isFinite(remaining)) args.push("--timeout", String(remaining / 1_000));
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
