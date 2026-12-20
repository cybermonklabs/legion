import { existsSync, readdirSync, readFileSync } from "node:fs";
import { until } from "./wait";

// Whether a process is still running, the wait for it to end, and how to find and kill one, for a
// process the test did not spawn itself (a command's child, a helper a script left running), which
// has no `exited` to await. Nothing announces such a process's end to the test's process, so it is
// read off the system: a pid `kill(pid, 0)` no longer answers, a zombie, which has ended and waits
// only for whatever adopted it to reap it (under load that reap has taken over a second), or a pid
// a new process has taken since, which /proc tells by its start time.

const PROC = existsSync("/proc/self/stat");

/** A process by its pid and its start, so that a later process that took the pid is never taken
 *  for it. */
export interface Owned {
  readonly pid: number;
  readonly start: string;
}

/** The state (`S`, `R`, `Z`...), the process group and the start time, in clock ticks since boot,
 *  of the process with this pid, from /proc/<pid>/stat; undefined once it is gone. */
export function procStat(
  pid: number
): { readonly state: string; readonly group: number; readonly start: string } | undefined {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf-8");
  } catch {
    return undefined;
  }
  // "pid (comm) state ppid pgrp ...": comm can hold spaces and parentheses, so the fields are read
  // after its last ")". The start time is field 22, the 20th after comm.
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  return { state: fields[0] ?? "", group: Number(fields[2]), start: fields[19] ?? "" };
}

/** The process with this pid and its start read now, as the one element, or none once it is gone
 *  or where there is no /proc. */
export function ownedNow(pid: number): Owned[] {
  const start = procStat(pid)?.start;
  return start === undefined ? [] : [{ pid, start }];
}

/** Each process whose pid `match` takes, from the entries of /proc, with its start. */
export function processesWhere(match: (pid: number) => boolean): Owned[] {
  return readdirSync("/proc").flatMap((name) =>
    /^\d+$/.test(name) && match(Number(name)) ? ownedNow(Number(name)) : []
  );
}

/** The arguments of the process with this pid, from /proc/<pid>/cmdline; none once it is gone or
 *  a zombie. */
export function commandLine(pid: number): string[] {
  let text: string;
  try {
    text = readFileSync(`/proc/${pid}/cmdline`, "utf-8");
  } catch {
    return [];
  }
  return text === "" ? [] : text.split("\0").slice(0, -1);
}

/** Throws unless `pid` names one process: a positive integer. `kill(0, 0)` and `kill(-n, 0)`
 *  name a process group, and a pid read from an empty or garbled file is 0 or NaN, which would
 *  read as a process already ended. */
function oneProcess(pid: number): void {
  if (!Number.isInteger(pid) || pid <= 0) {
    throw new Error(`${pid} is no process id: a process id is a positive integer`);
  }
}

function running(pid: number, start: string | undefined): boolean {
  try {
    process.kill(pid, 0);
  } catch {
    return false;
  }
  // Without /proc (macOS), a zombie reads as running until it is reaped.
  if (!PROC) return true;
  const stat = procStat(pid);
  return stat !== undefined && stat.state !== "Z" && (start === undefined || stat.start === start);
}

export function processRunning(pid: number): boolean {
  oneProcess(pid);
  return running(pid, undefined);
}

/** Whether `owned` still runs: its pid answers, names the process it was read with, and is no
 *  zombie. */
export function runs(owned: Owned): boolean {
  return running(owned.pid, owned.start);
}

/** Sends SIGKILL to `owned` if its pid still names it. */
export function killProcess(owned: Owned): void {
  if (procStat(owned.pid)?.start !== owned.start) return;
  try {
    process.kill(owned.pid, "SIGKILL");
  } catch {
    // It ended between the look and the kill.
  }
}

/**
 * Resolves once the process with this pid has ended: it is gone, a zombie, or its pid names a
 * process started since this call. An already-ended process starts no wait. Otherwise `until`
 * waits for that same process to end at the row's deadline, naming the pid on failure.
 * Rejects for a pid that is not a positive integer.
 */
export async function processEnded(pid: number): Promise<void> {
  oneProcess(pid);
  const start = PROC ? procStat(pid)?.start : undefined;
  if (!running(pid, start)) return;
  await until(`process ${pid} to end`, () => !running(pid, start));
}
