import { readFileSync } from "node:fs";

export const LAUNCHED_AGENT = "LEGION_LAUNCHED_AGENT";
export const LAUNCH_REPORT_FD = "LEGION_LAUNCH_REPORT_FD";
export const LAUNCH_DATA_FD = "LEGION_LAUNCH_DATA_FD";

export function matchesLaunchedAgent(marker: string | undefined): boolean {
  if (marker === undefined) return false;
  const ownPid = `${process.pid}:`;
  if (!marker.startsWith(ownPid)) return false;
  const tick = marker.slice(ownPid.length);
  if (!/^[1-9][0-9]{0,19}$/u.test(tick)) return false;
  try {
    const stat = readFileSync("/proc/self/stat", "utf8");
    const nameEnd = stat.lastIndexOf(") ");
    if (nameEnd === -1) return false;
    return stat.slice(nameEnd + 2).split(" ")[19] === tick;
  } catch {
    return false;
  }
}
