import { existsSync, readdirSync, readFileSync } from "node:fs";
import { until } from "./wait";

const PROC = existsSync("/proc/self/stat");

export interface Owned {
  readonly pid: number;
  readonly start: string;
}

export function parseProcStat(stat: string): {
  readonly state: string;
  readonly group: number;
  readonly start: string;
} {
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  return { state: fields[0] ?? "", group: Number(fields[2]), start: fields[19] ?? "" };
}

export function procStat(
  pid: number
): { readonly state: string; readonly group: number; readonly start: string } | undefined {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf-8");
  } catch {
    return undefined;
  }
  return parseProcStat(stat);
}

export function ownedNow(pid: number): Owned[] {
  const start = procStat(pid)?.start;
  return start === undefined ? [] : [{ pid, start }];
}

export function processesWhere(match: (pid: number) => boolean): Owned[] {
  return readdirSync("/proc").flatMap((name) =>
    /^\d+$/.test(name) && match(Number(name)) ? ownedNow(Number(name)) : []
  );
}

export function commandLine(pid: number): string[] {
  let text: string;
  try {
    text = readFileSync(`/proc/${pid}/cmdline`, "utf-8");
  } catch {
    return [];
  }
  return text === "" ? [] : text.split("\0").slice(0, -1);
}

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
  if (!PROC) return true;
  const stat = procStat(pid);
  return stat !== undefined && stat.state !== "Z" && (start === undefined || stat.start === start);
}

export function processRunning(pid: number): boolean {
  oneProcess(pid);
  return running(pid, undefined);
}

export function runs(owned: Owned): boolean {
  return running(owned.pid, owned.start);
}

export function killProcess(owned: Owned): void {
  if (procStat(owned.pid)?.start !== owned.start) return;
  try {
    process.kill(owned.pid, "SIGKILL");
  } catch {}
}

export async function processEnded(pid: number): Promise<void> {
  oneProcess(pid);
  const start = PROC ? procStat(pid)?.start : undefined;
  if (!running(pid, start)) return;
  await until(`process ${pid} to end`, () => !running(pid, start));
}
