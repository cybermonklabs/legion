import { dlopen, FFIType, type Library } from "bun:ffi";
import { realpathSync } from "node:fs";
import * as path from "node:path";
import {
  LAUNCH_DATA_FD,
  LAUNCH_REPORT_FD,
  LAUNCHED_AGENT,
  matchesLaunchedAgent,
} from "./launched-agent";

export const NOT_DUMPABLE_PARENT = "LEGION_NOT_DUMPABLE_PARENT";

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

function parentPid(value: string | undefined): number | undefined {
  if (value === undefined) return undefined;
  if (!/^[1-9][0-9]*$/.test(value)) {
    throw new Error(`not-dumpable preload: ${NOT_DUMPABLE_PARENT} is "${value}", not a pid`);
  }
  return Number(value);
}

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

function namesThisFile(value: string | undefined): boolean {
  if (value === undefined) return false;
  try {
    return realpathSync(path.resolve(value)) === self;
  } catch {
    return false;
  }
}

interface OptionToken {
  readonly start: number;
  readonly end: number;
  readonly value: string;
}

function tokenizeOptions(options: string): OptionToken[] {
  const tokens: OptionToken[] = [];
  let index = 0;
  while (index < options.length) {
    while (index < options.length && /\s/.test(options[index])) index += 1;
    if (index >= options.length) break;
    const start = index;
    let value = "";
    let quote: "'" | '"' | undefined;
    while (index < options.length) {
      const char = options[index];
      if (quote !== undefined) {
        if (char === quote) quote = undefined;
        else value += char;
      } else if (char === "'" || char === '"') {
        quote = char;
      } else if (/\s/.test(char)) {
        break;
      } else {
        value += char;
      }
      index += 1;
    }
    tokens.push({ start, end: index, value });
  }
  return tokens;
}

function withoutThisPreload(options: string | undefined): string | undefined {
  if (options === undefined) return undefined;
  const tokens = tokenizeOptions(options);
  const removed: Array<{ readonly start: number; readonly end: number }> = [];
  for (let index = 0; index < tokens.length; index += 1) {
    const token = tokens[index];
    if (token.value === "--preload" && namesThisFile(tokens[index + 1]?.value)) {
      removed.push({ start: token.start, end: tokens[index + 1].end });
      index += 1;
    } else if (
      token.value.startsWith("--preload=") &&
      namesThisFile(token.value.slice("--preload=".length))
    ) {
      removed.push({ start: token.start, end: token.end });
    }
  }
  if (removed.length === 0) return undefined;
  let kept = options;
  for (let index = removed.length - 1; index >= 0; index -= 1) {
    const { start, end } = removed[index];
    let before = start;
    while (before > 0 && /\s/.test(kept[before - 1])) before -= 1;
    let after = end;
    while (after < kept.length && /\s/.test(kept[after])) after += 1;
    kept =
      after < kept.length
        ? kept.slice(0, start) + kept.slice(after)
        : kept.slice(0, before) + kept.slice(end);
  }
  return kept.trim() === "" ? "" : kept;
}

const self = realpathSync(import.meta.path);
const parent = parentPid(process.env[NOT_DUMPABLE_PARENT]);
const libc = openLibc();
try {
  if (matchesLaunchedAgent(process.env[LAUNCHED_AGENT]) || parent === process.ppid) {
    libc.symbols.prctl(PR_SET_DUMPABLE, 0, 0, 0, 0);
    const dumpable = libc.symbols.prctl(PR_GET_DUMPABLE, 0, 0, 0, 0);
    if (dumpable !== 0) {
      throw new Error(
        `not-dumpable preload: prctl(PR_GET_DUMPABLE) read ${dumpable} after prctl(PR_SET_DUMPABLE, 0) in agent process ${process.pid}, so the launcher would refuse its session connection`
      );
    }
  }

  if (parent !== undefined) setBoth(NOT_DUMPABLE_PARENT, undefined);
  setBoth(LAUNCHED_AGENT, undefined);
  setBoth(LAUNCH_REPORT_FD, undefined);
  setBoth(LAUNCH_DATA_FD, undefined);
  const kept = withoutThisPreload(process.env.BUN_OPTIONS);
  if (kept !== undefined) setBoth("BUN_OPTIONS", kept === "" ? undefined : kept);
} finally {
  libc.close();
}
