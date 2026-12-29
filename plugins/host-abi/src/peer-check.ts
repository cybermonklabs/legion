import { spawnSync } from "node:child_process";
import { readFileSync } from "node:fs";

const PS_TIMEOUT_MS = 1_000;

function readPpidFromProc(pid: number): number | undefined {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const closeParen = stat.lastIndexOf(")");
    if (closeParen < 0) return undefined;
    const fields = stat.slice(closeParen + 2).split(" ");
    const ppid = Number(fields[1]);
    return Number.isFinite(ppid) && ppid > 0 ? ppid : undefined;
  } catch {
    return undefined;
  }
}

function readPpidFromPs(pid: number): number | undefined {
  const result = spawnSync("ps", ["-o", "ppid=", "-p", String(pid)], {
    env: { LC_ALL: "C", PATH: process.env["PATH"] ?? "/usr/bin:/bin", TZ: "UTC" },
    timeout: PS_TIMEOUT_MS,
    encoding: "utf8",
  });
  if (result.status !== 0) return undefined;
  const ppid = Number(result.stdout.trim());
  return Number.isFinite(ppid) && ppid > 0 ? ppid : undefined;
}

export function readPpid(pid: number): number | undefined {
  if (pid <= 0) return undefined;
  return readPpidFromProc(pid) ?? readPpidFromPs(pid);
}

export function isDescendantOf(pid: number, ancestor: number): boolean {
  if (pid <= 0 || ancestor <= 0) return false;
  if (pid === ancestor) return true;
  const visited = new Set<number>();
  let current = pid;
  while (current > 1) {
    if (current === ancestor) return true;
    if (visited.has(current)) return false;
    visited.add(current);
    const parent = readPpid(current);
    if (parent === undefined) return false;
    current = parent;
  }
  return false;
}

export function processExists(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}
