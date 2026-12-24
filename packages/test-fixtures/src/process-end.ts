import { existsSync, readFileSync } from "node:fs";
import { until } from "./wait";

const PROC = existsSync("/proc/self/stat");

export function parseProcStat(stat: string): { readonly state: string; readonly start: string } {
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  return { state: fields[0] ?? "", start: fields[19] ?? "" };
}

function procStat(pid: number): { readonly state: string; readonly start: string } | undefined {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf-8");
  } catch {
    return undefined;
  }
  return parseProcStat(stat);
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

export async function processEnded(pid: number): Promise<void> {
  oneProcess(pid);
  const start = PROC ? procStat(pid)?.start : undefined;
  if (!running(pid, start)) return;
  await until(`process ${pid} to end`, () => !running(pid, start));
}
