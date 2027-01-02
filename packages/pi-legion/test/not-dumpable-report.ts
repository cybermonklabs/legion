import { CString, dlopen, FFIType } from "bun:ffi";
import { spawnSync } from "node:child_process";
import { readdirSync, readFileSync, statSync } from "node:fs";

interface PreloadNames {
  readonly BUN_OPTIONS: string | null;
  readonly LEGION_NOT_DUMPABLE_PARENT: string | null;
  readonly LEGION_LAUNCHED_AGENT: string | null;
  readonly LEGION_LAUNCH_REPORT_FD: string | null;
  readonly LEGION_LAUNCH_DATA_FD: string | null;
}

interface EchoChild {
  readonly status: number | null;
  readonly out: string;
}

export interface ProcessReading {
  readonly pid: number;
  readonly ppid: number;
  readonly uid: number;
  readonly dumpable: number;
  readonly statusOwner: number;
  readonly procOwner: number;
  readonly handed: PreloadNames | null;
  readonly processEnv: PreloadNames;
  readonly cEnv: PreloadNames;
}

export interface NotDumpableReport extends ProcessReading {
  readonly children: {
    readonly nodeChildProcess: EchoChild;
    readonly bunSpawnProcessEnv: EchoChild;
    readonly waited: number;
  };
  readonly grandchild: ProcessReading;
  readonly own: { readonly statusLines: number; readonly fds: number; readonly mapsLines: number };
}

const libc = dlopen("libc.so.6", {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  getenv: { args: [FFIType.ptr], returns: FFIType.ptr },
}).symbols;

function names(read: (name: string) => string | undefined): PreloadNames {
  return {
    BUN_OPTIONS: read("BUN_OPTIONS") ?? null,
    LEGION_NOT_DUMPABLE_PARENT: read("LEGION_NOT_DUMPABLE_PARENT") ?? null,
    LEGION_LAUNCHED_AGENT: read("LEGION_LAUNCHED_AGENT") ?? null,
    LEGION_LAUNCH_REPORT_FD: read("LEGION_LAUNCH_REPORT_FD") ?? null,
    LEGION_LAUNCH_DATA_FD: read("LEGION_LAUNCH_DATA_FD") ?? null,
  };
}

function startedWith(): PreloadNames | null {
  let text: string;
  try {
    text = readFileSync("/proc/self/environ", "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "EACCES") return null;
    throw error;
  }
  const started = new Map(
    text
      .split("\0")
      .map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)])
  );
  return names((name) => started.get(name));
}

const reading: ProcessReading = {
  pid: process.pid,
  ppid: process.ppid,
  uid: process.getuid?.() ?? -1,
  dumpable: libc.prctl(3, 0, 0, 0, 0),
  statusOwner: statSync("/proc/self/status").uid,
  procOwner: statSync(`/proc/${process.pid}`).uid,
  handed: startedWith(),
  processEnv: names((name) => process.env[name]),
  cEnv: names((name) => {
    const value = libc.getenv(Buffer.from(`${name}\0`));
    return value === null ? undefined : new CString(value).toString();
  }),
};

if (process.argv[2] === "--grandchild") {
  console.log(JSON.stringify(reading));
} else {
  const printNames = process.argv[2];
  if (printNames === undefined) throw new Error("usage: not-dumpable-report.ts <shell command>");
  const echo = ["sh", "-c", printNames];
  const viaNode = spawnSync(echo[0], echo.slice(1), { encoding: "utf8" });
  const viaProcessEnv = Bun.spawnSync(echo, { env: process.env });
  const grandchild = Bun.spawn([process.execPath, import.meta.path, "--grandchild"], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err, exit] = await Promise.all([
    new Response(grandchild.stdout).text(),
    new Response(grandchild.stderr).text(),
    grandchild.exited,
  ]);
  if (exit !== 0) throw new Error(`the Bun grandchild exited ${exit}:\n${err}`);
  const report: NotDumpableReport = {
    ...reading,
    children: {
      nodeChildProcess: { status: viaNode.status, out: viaNode.stdout },
      bunSpawnProcessEnv: { status: viaProcessEnv.exitCode, out: viaProcessEnv.stdout.toString() },
      waited: await Bun.spawn(["sh", "-c", "exit 0"]).exited,
    },
    grandchild: JSON.parse(out) as ProcessReading,
    own: {
      statusLines: readFileSync("/proc/self/status", "utf8").split("\n").length,
      fds: readdirSync("/proc/self/fd").length,
      mapsLines: readFileSync("/proc/self/maps", "utf8").split("\n").length,
    },
  };
  console.log(JSON.stringify(report));
}
