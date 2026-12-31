import { dlopen, read } from "bun:ffi";
import { constants } from "node:os";
import { getSystemErrorName } from "node:util";
import { checkWakeDeadline } from "./wake-deadline.ts";

const { symbols: libc } = dlopen("libc.so.6", {
  flock: { args: ["i32", "i32"], returns: "i32" },
  __errno_location: { args: [], returns: "ptr" },
});

const LOCK_EX = 2;
const LOCK_NB = 4;

export async function acquireExclusiveFlock(fd: number, waitMs: number): Promise<boolean> {
  const end = performance.now() + waitMs;
  do {
    checkWakeDeadline();
    if (libc.flock(fd, LOCK_EX | LOCK_NB) === 0) return true;
    const location = libc.__errno_location();
    if (location === null) throw new Error("flock failed without an errno address");
    const errno = read.i32(location);
    if (errno !== constants.errno.EWOULDBLOCK && errno !== constants.errno.EINTR) {
      throw new Error(`flock failed: ${getSystemErrorName(-errno)}`);
    }
    const remaining = end - performance.now();
    if (remaining <= 0) break;
    await Bun.sleep(Math.min(remaining, 20));
  } while (performance.now() < end);
  checkWakeDeadline();
  return false;
}
