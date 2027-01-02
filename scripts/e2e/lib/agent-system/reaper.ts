// Runs one command as a child subreaper (PR_SET_CHILD_SUBREAPER), so that every process the
// command leaves behind is re-parented here and not to init, whatever session, environment or
// directory it moved to. harness.ts finds what is left below this process at the stop.
//
//   bun reaper.ts STATUS COMMAND...
//
// SIGTERM, SIGINT and SIGHUP pass on to COMMAND. When COMMAND ends, STATUS holds
// {"exit": N|null, "signal": NAME|null}, and this process waits until it is killed, so that
// what COMMAND left stays below it.
import { dlopen, FFIType } from "bun:ffi";
import { renameSync, writeFileSync } from "node:fs";
import type { Subprocess } from "bun";

const subreaper = 36;
const [status, ...argv] = process.argv.slice(2);
if (!status || argv.length === 0) {
  console.error("usage: bun reaper.ts STATUS COMMAND...");
  process.exit(125);
}
let made = false;
try {
  const libc = dlopen("libc.so.6", {
    prctl: {
      args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
      returns: FFIType.i32,
    },
  });
  made = libc.symbols.prctl(subreaper, 1, 0, 0, 0) === 0;
} catch (error) {
  console.error(`reaper: libc.so.6 cannot be loaded: ${error}`);
}
if (!made) {
  console.error("reaper: this process could not become a child subreaper");
  process.exit(125);
}
const forwarded = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
// The handlers come before the spawn, so that a signal which arrives first still reaches COMMAND.
let child: Subprocess | undefined;
let asked: (typeof forwarded)[number] | undefined;
for (const signal of forwarded)
  process.on(signal, () => {
    asked ??= signal;
    if (child && child.exitCode === null && child.signalCode === null) child.kill(signal);
  });
child = Bun.spawn(argv, { stdin: "ignore", stdout: "inherit", stderr: "inherit" });
if (asked) child.kill(asked);
await child.exited;
writeFileSync(
  `${status}.new`,
  `${JSON.stringify({ exit: child.exitCode, signal: child.signalCode ?? null })}\n`
);
renameSync(`${status}.new`, status);
setInterval(() => {}, 1 << 30);
