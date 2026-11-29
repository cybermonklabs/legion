// The Bun process test/not-dumpable-preload.test.ts starts with preload/not-dumpable.ts named in
// its BUN_OPTIONS: it prints one JSON line of what it reads of itself once the preload has run, and
// of what the children it starts are handed. It reads the C environment through getenv(3), because
// process.env is Bun's own copy of it.
import { CString, dlopen, FFIType } from "bun:ffi";
import { spawnSync } from "node:child_process";
import { readdirSync, readFileSync, statSync } from "node:fs";

/** The two names the preload removes, each as one reader found it: null where it is unset. */
export interface PreloadNames {
  readonly BUN_OPTIONS: string | null;
  readonly LEGION_NOT_DUMPABLE_PARENT: string | null;
}

/** A child's exit status and what it printed: both names as it was handed them. */
export interface EchoChild {
  readonly status: number | null;
  readonly out: string;
}

export interface NotDumpableReport {
  readonly pid: number;
  readonly ppid: number;
  readonly uid: number;
  /** prctl(PR_GET_DUMPABLE). */
  readonly dumpable: number;
  /** The owners of /proc/self/status, which turns root's in a process that is not dumpable, and
   *  of /proc/<pid>, which stays the process's own. */
  readonly statusOwner: number;
  readonly procOwner: number;
  readonly processEnv: PreloadNames;
  readonly cEnv: PreloadNames;
  readonly children: {
    readonly nodeChildProcess: EchoChild;
    readonly bunSpawnProcessEnv: EchoChild;
    /** Bun.spawn with no `env`, which hands a child Bun's startup copy of the environment. */
    readonly bunSpawnNoEnv: EchoChild;
    /** The exit status of a child started and waited for. */
    readonly waited: number;
  };
  /** What the process reads of its own /proc files: lines of status and maps, entries of fd. */
  readonly own: { readonly statusLines: number; readonly fds: number; readonly mapsLines: number };
}

const libc = dlopen("libc.so.6", {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  getenv: { args: [FFIType.ptr], returns: FFIType.ptr },
}).symbols;

/** A child that prints both names as it was handed them: the shell command the test passes as the
 *  first argument. */
const printNames = process.argv[2];
if (printNames === undefined) throw new Error("usage: not-dumpable-report.ts <shell command>");
const ECHO = ["sh", "-c", printNames];

function names(read: (name: string) => string | null): PreloadNames {
  return {
    BUN_OPTIONS: read("BUN_OPTIONS"),
    LEGION_NOT_DUMPABLE_PARENT: read("LEGION_NOT_DUMPABLE_PARENT"),
  };
}

const viaNode = spawnSync(ECHO[0], ECHO.slice(1), { encoding: "utf8" });
const viaProcessEnv = Bun.spawnSync(ECHO, { env: process.env });
const viaNoEnv = Bun.spawnSync(ECHO);
const report: NotDumpableReport = {
  pid: process.pid,
  ppid: process.ppid,
  uid: process.getuid?.() ?? -1,
  dumpable: libc.prctl(3, 0, 0, 0, 0),
  statusOwner: statSync("/proc/self/status").uid,
  procOwner: statSync(`/proc/${process.pid}`).uid,
  processEnv: names((name) => process.env[name] ?? null),
  cEnv: names((name) => {
    const value = libc.getenv(Buffer.from(`${name}\0`));
    return value === null ? null : new CString(value).toString();
  }),
  children: {
    nodeChildProcess: { status: viaNode.status, out: viaNode.stdout },
    bunSpawnProcessEnv: { status: viaProcessEnv.exitCode, out: viaProcessEnv.stdout.toString() },
    bunSpawnNoEnv: { status: viaNoEnv.exitCode, out: viaNoEnv.stdout.toString() },
    waited: await Bun.spawn(["sh", "-c", "exit 0"]).exited,
  },
  own: {
    statusLines: readFileSync("/proc/self/status", "utf8").split("\n").length,
    fds: readdirSync("/proc/self/fd").length,
    mapsLines: readFileSync("/proc/self/maps", "utf8").split("\n").length,
  },
};
console.log(JSON.stringify(report));
