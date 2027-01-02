import { readFileSync } from "node:fs";
import { constants } from "node:os";

export function ignoresSignal(pid: number, signal: NodeJS.Signals): boolean {
  try {
    const mask = /^SigIgn:\s*([0-9a-f]+)\s*$/m.exec(
      readFileSync(`/proc/${pid}/status`, "utf8")
    )?.[1];
    const number = constants.signals[signal];
    return (
      mask !== undefined &&
      number !== undefined &&
      ((BigInt(`0x${mask}`) >> BigInt(number - 1)) & 1n) === 1n
    );
  } catch {
    return false;
  }
}

export function skipWithoutIgnoreMasks(file: string): boolean {
  let readable = false;
  try {
    readable = /^SigIgn:/m.test(readFileSync("/proc/self/status", "utf8"));
  } catch {
    readable = false;
  }
  if (readable) return false;
  if (process.env["GITHUB_ACTIONS"] === "true" && process.platform === "linux") {
    console.error(
      `${file}: this machine's /proc/self/status names no ignored signals (no SigIgn line, or no ` +
        "/proc) on GitHub Actions on Linux, where it must, so the rows that read them run and fail."
    );
    return false;
  }
  console.error(
    `${file}: the rows that read which signals a process ignores are skipped, since this ` +
      "machine's /proc/self/status names none (no SigIgn line, or no /proc)."
  );
  return true;
}
