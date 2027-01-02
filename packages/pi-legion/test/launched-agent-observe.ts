import { CString, dlopen, FFIType, ptr } from "bun:ffi";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  readdirSync,
  readFileSync,
  readlinkSync,
  readSync,
  realpathSync,
  writeSync,
} from "node:fs";

// What a launched-agent subject records about itself: once from a test preload that Bun runs before
// the production preload, and once from the subject's own code after it.

export const OBSERVED_NAMES = [
  "LEGION_LAUNCHED_AGENT",
  "LEGION_LAUNCH_REPORT_FD",
  "LEGION_LAUNCH_DATA_FD",
  "LEGION_NOT_DUMPABLE_PARENT",
  "BUN_OPTIONS",
] as const;

export type ObservedValues = Record<(typeof OBSERVED_NAMES)[number], string | null>;

export interface Loader {
  readonly path: string;
  readonly digest: string;
}

export interface Observation {
  readonly stage: "before" | "after";
  readonly pid: number;
  readonly parent: number;
  readonly tick: string;
  readonly dumpable: number;
  readonly processEnv: ObservedValues;
  readonly cEnv: ObservedValues;
  /** Each open descriptor's identity, keyed by its number: descriptor 3 is the launch report's. */
  readonly descriptors: Readonly<Record<string, string>>;
  readonly loaders: readonly Loader[];
}

export interface AfterObservation extends Observation {
  readonly children: { readonly bunSpawn: string; readonly nodeSpawn: string };
}

/** The shell command whose output names each observed variable, or "unset". */
export const PRINT_OBSERVED = `printf '[%s]' ${OBSERVED_NAMES.map((name) => `"\${${name}-unset}"`).join(" ")}`;

const libc = dlopen("libc.so.6", {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  getenv: { args: [FFIType.ptr], returns: FFIType.ptr },
}).symbols;

function values(read: (name: string) => string | undefined): ObservedValues {
  const out: Partial<Record<(typeof OBSERVED_NAMES)[number], string | null>> = {};
  for (const name of OBSERVED_NAMES) out[name] = read(name) ?? null;
  return out as ObservedValues;
}

function cValue(name: string): string | undefined {
  const cName = Buffer.from(`${name}\0`);
  const value = libc.getenv(ptr(cName));
  return value === null ? undefined : new CString(value).toString();
}

function ownStat(): { pid: number; parent: number; tick: string } {
  const stat = readFileSync("/proc/self/stat", "utf8");
  const nameEnd = stat.lastIndexOf(") ");
  const fields = stat
    .slice(nameEnd + 2)
    .trim()
    .split(" ");
  return {
    pid: Number(stat.slice(0, stat.indexOf(" "))),
    parent: Number(fields[1]),
    tick: fields[19],
  };
}

function descriptors(): Record<string, string> {
  const out: Record<string, string> = {};
  for (const fd of readdirSync("/proc/self/fd")) {
    try {
      out[fd] = readlinkSync(`/proc/self/fd/${fd}`);
    } catch (error) {
      // The descriptor readdir itself held is closed by now.
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }
  return out;
}

function loaders(): Loader[] {
  return (process.env.BUN_OPTIONS ?? "")
    .split(/\s+/u)
    .filter((token) => token.startsWith("--preload="))
    .map((token) => {
      const path = realpathSync(token.slice("--preload=".length));
      return { path, digest: createHash("sha256").update(readFileSync(path)).digest("hex") };
    });
}

export function observe(stage: "before" | "after"): Observation {
  return {
    stage,
    ...ownStat(),
    dumpable: libc.prctl(3, 0, 0, 0, 0),
    processEnv: values((name) => process.env[name]),
    cEnv: values(cValue),
    descriptors: descriptors(),
    loaders: loaders(),
  };
}

export function children(): AfterObservation["children"] {
  const command = ["/bin/sh", "-c", PRINT_OBSERVED];
  return {
    bunSpawn: Bun.spawnSync(command, { env: process.env }).stdout.toString(),
    nodeSpawn: spawnSync(command[0], command.slice(1), { encoding: "utf8" }).stdout,
  };
}

export function emit(record: object): void {
  writeSync(1, `${JSON.stringify(record)}\n`);
}

/** Waits for the test to read this live process and release it with one line on stdin. */
export function hold(): void {
  const byte = Buffer.alloc(1);
  for (;;) {
    if (readSync(0, byte, 0, 1, null) === 0 || byte[0] === 0x0a) return;
  }
}
