import { dlopen } from "bun:ffi";
import { closeSync, constants, openSync } from "node:fs";

const LOCK_SH = 1;
const LOCK_NB = 4;
const encoder = new TextEncoder();
const libc = (() => {
  try {
    return dlopen("libc.so.6", { flock: { args: ["i32", "i32"], returns: "i32" } });
  } catch {
    return undefined;
  }
})();

export function tryFixtureLedgerLocationLock(command: readonly string[], lockPath: string) {
  if (!libc || command[0] !== "flock" || command[1] !== "--shared") return;
  const expected = [
    "flock",
    "--shared",
    "--wait",
    "5",
    "--conflict-exit-code",
    "75",
    "--no-fork",
    lockPath,
    "sh",
    "-c",
    "printf 'locked\\n' && exec cat >/dev/null",
  ];
  if (command.length !== expected.length || !expected.every((arg, i) => command[i] === arg)) return;

  let fd: number;
  try {
    fd = openSync(lockPath, constants.O_RDONLY | constants.O_CREAT, 0o666);
  } catch {
    return;
  }
  if (libc.symbols.flock(fd, LOCK_SH | LOCK_NB) !== 0) {
    closeSync(fd);
    return;
  }

  const { promise: exited, resolve: finish } = Promise.withResolvers<number>();
  const stdout = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(encoder.encode("locked\n"));
      void exited.then(() => controller.close());
    },
  });
  let released = false;
  return {
    exited,
    stdout,
    stderr: new Blob().stream(),
    stdin: {
      end() {
        if (released) return;
        released = true;
        closeSync(fd);
        finish(0);
      },
    },
  };
}
