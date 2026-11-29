// The preload that makes a microVM pod's agent not dumpable. `legion worker-shim` starts the agent
// (Oh My Pi, a compiled Bun program) with `BUN_OPTIONS="--preload=<this file>"`, this file being
// `preload/not-dumpable.ts` under the package root (`files` ships it): in the worker image,
// `/opt/legion/pi-legion/preload/not-dumpable.ts`. Beside it the shim sets
// LEGION_NOT_DUMPABLE_PARENT to its own pid. Bun runs a preload inside the process before the
// program's own code, so the agent is not dumpable before it first connects to the session socket.
//
// Why: the launcher admits the agent's own connection with the session writer token, so no command
// the agent runs may act as the agent through ptrace access to it (`/proc/<pid>/mem`, `ptrace`,
// `pidfd_getfd`). On gVisor Yama's ptrace_scope refuses that; a microVM guest has no Yama. A
// process that is not dumpable refuses ptrace access to every caller without CAP_SYS_PTRACE in its
// user namespace, which the agent's commands lack, so the launcher's microVM check takes that state
// in Yama's place. The shim cannot set it for the agent: an exec makes a process dumpable again.
//
// Only the agent turns not dumpable: the process whose parent is the pid the variable names. A Bun
// child of the agent that runs this file too (a spawn with no `env` hands it Bun's startup copy of
// the environment, which still names both) stays dumpable: the memory guard raises such a child's
// oom_score_adj to 1000, so the guest's out-of-memory kill takes it before the agent, and it can
// write only a dumpable process's: a child left at the agent's score could get Oh My Pi killed in
// its place.
//
// Every process that loads this file removes its own `--preload` word from BUN_OPTIONS, keeping the
// other words, and removes LEGION_NOT_DUMPABLE_PARENT, so no command the agent's shell starts names
// either, and no later process can match by a reused pid. Each is removed from process.env and from
// the C environment: Bun's process.env is a copy, and Oh My Pi's shell starts each command from the
// C environment, with process.env laid over it, which adds keys and removes none.
import { dlopen, FFIType, type Library } from "bun:ffi";
import { realpathSync } from "node:fs";
import * as path from "node:path";

/** The variable `legion worker-shim` sets beside BUN_OPTIONS: its own pid, in decimal. */
export const NOT_DUMPABLE_PARENT = "LEGION_NOT_DUMPABLE_PARENT";

/** prctl(2)'s options, from <linux/prctl.h>. */
const PR_GET_DUMPABLE = 3;
const PR_SET_DUMPABLE = 4;

const SYMBOLS = {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  setenv: { args: [FFIType.ptr, FFIType.ptr, FFIType.i32], returns: FFIType.i32 },
  unsetenv: { args: [FFIType.ptr], returns: FFIType.i32 },
} as const;

/** glibc's C library, else the generic name a musl system gives it. */
function openLibc(): Library<typeof SYMBOLS> {
  const failures: string[] = [];
  for (const soname of ["libc.so.6", "libc.so"]) {
    try {
      return dlopen(soname, SYMBOLS);
    } catch (error) {
      failures.push(`${soname}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  throw new Error(`not-dumpable preload: no C library loads (${failures.join("; ")})`);
}

/** The pid `value` names, or undefined where the variable is unset; any other value is refused. */
function parentPid(value: string | undefined): number | undefined {
  if (value === undefined) return undefined;
  if (!/^[1-9][0-9]*$/.test(value)) {
    throw new Error(`not-dumpable preload: ${NOT_DUMPABLE_PARENT} is "${value}", not a pid`);
  }
  return Number(value);
}

/** Sets `name` to `value` in process.env and in the C environment, or removes it from both. */
function setBoth(name: string, value: string | undefined): void {
  const cName = Buffer.from(`${name}\0`);
  if (value === undefined) {
    delete process.env[name];
    if (libc.symbols.unsetenv(cName) !== 0) {
      throw new Error(`not-dumpable preload: unsetenv(${name}) failed`);
    }
  } else {
    process.env[name] = value;
    if (libc.symbols.setenv(cName, Buffer.from(`${value}\0`), 1) !== 0) {
      throw new Error(`not-dumpable preload: setenv(${name}) failed`);
    }
  }
}

/** Whether a `--preload` value names this file. Bun resolves the value against the working
 *  directory and through any symlink before it loads it, and so does this. */
function namesThisFile(value: string | undefined): boolean {
  if (value === undefined) return false;
  try {
    return realpathSync(path.resolve(value)) === self;
  } catch {
    return false;
  }
}

/** The words of `options` without this file's `--preload=<path>` or `--preload <path>`, or
 *  undefined where it names no such word. Words are split on whitespace, as the shim writes them. */
function withoutThisPreload(options: string | undefined): string[] | undefined {
  if (options === undefined) return undefined;
  const words = options.split(/\s+/).filter((word) => word !== "");
  const kept: string[] = [];
  for (let index = 0; index < words.length; index += 1) {
    const word = words[index];
    if (word === "--preload" && namesThisFile(words[index + 1])) index += 1;
    else if (!(word.startsWith("--preload=") && namesThisFile(word.slice("--preload=".length)))) {
      kept.push(word);
    }
  }
  return kept.length === words.length ? undefined : kept;
}

const self = realpathSync(import.meta.path);
const parent = parentPid(process.env[NOT_DUMPABLE_PARENT]);
const libc = openLibc();
try {
  if (parent === process.ppid) {
    libc.symbols.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);
    const dumpable = libc.symbols.prctl(PR_GET_DUMPABLE, 0, 0, 0, 0);
    if (dumpable !== 0) {
      throw new Error(
        `not-dumpable preload: prctl(PR_GET_DUMPABLE) read ${dumpable} after prctl(PR_SET_DUMPABLE, 0) in process ${process.pid}, whose parent ${parent} is the agent's shim, so the launcher would refuse its session connection`
      );
    }
  }

  if (parent !== undefined) setBoth(NOT_DUMPABLE_PARENT, undefined);
  const kept = withoutThisPreload(process.env.BUN_OPTIONS);
  if (kept !== undefined) setBoth("BUN_OPTIONS", kept.length === 0 ? undefined : kept.join(" "));
} finally {
  // The module makes no native call after this one; the C library itself stays loaded.
  libc.close();
}
