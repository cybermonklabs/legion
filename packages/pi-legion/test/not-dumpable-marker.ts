// The second preload test/not-dumpable-preload.test.ts hands Oh My Pi, after
// preload/not-dumpable.ts: Bun runs preloads in order and before the program's own code, so what
// this one reads is the process's state once that module has run and before Oh My Pi has. It
// appends one JSON line a process to the file NOT_DUMPABLE_MARKER_FILE names, synchronously, so the
// line is in the file before the program prints anything; a Bun child that runs it too writes a
// line of its own. It leaves the environment alone.

import { dlopen, FFIType } from "bun:ffi";
import { appendFileSync, statSync } from "node:fs";

const file = process.env.NOT_DUMPABLE_MARKER_FILE;
if (file !== undefined) {
  const { prctl } = dlopen("libc.so.6", {
    prctl: {
      args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
      returns: FFIType.i32,
    },
  }).symbols;
  appendFileSync(
    file,
    `${JSON.stringify({
      pid: process.pid,
      execPath: process.execPath,
      dumpable: prctl(3, 0, 0, 0, 0),
      statusOwner: statSync("/proc/self/status").uid,
      procOwner: statSync(`/proc/${process.pid}`).uid,
    })}\n`
  );
}
