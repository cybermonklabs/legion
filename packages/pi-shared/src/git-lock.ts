import { lstat } from "node:fs/promises";

type LockReport = readonly [opening: string, closing: string];
const GIT_LOCK_REPORTS: readonly LockReport[] = [
  ["The lockfile at '", "' might need manual deletion"],
  ['The lockfile at "', '" might need manual deletion'],
  ["Unable to create '", "': File exists"],
];

const LOCK_PATH_LIMIT = 4096;

export function lockPaths(output: string, [opening, closing]: LockReport): string[] {
  const paths: string[] = [];
  for (let from = 0; ; ) {
    const start = output.indexOf(opening, from);
    if (start < 0) break;
    const captureStart = start + opening.length;
    const end = output.indexOf(closing, captureStart + 1);
    if (end < 0) break;
    paths.push(output.slice(captureStart, end));
    from = end + closing.length;
  }
  return paths;
}

export function lockCandidates(capture: string, opening: string): string[] {
  const candidates: string[] = [];
  for (let pos = 0; pos < capture.length; ) {
    if (capture.length - pos < LOCK_PATH_LIMIT) {
      const candidate = capture.slice(pos);
      if (Buffer.byteLength(candidate, "utf8") < LOCK_PATH_LIMIT) candidates.push(candidate);
    }
    const idx = capture.indexOf(opening, pos);
    if (idx < 0) break;
    pos = idx + opening.length;
  }
  return candidates;
}

function age(ms: number): string {
  const total = Math.round(Math.abs(ms) / 1000);
  const sign = ms < 0 && total > 0 ? "-" : "";
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const seconds = total % 60;
  if (hours > 0) return `${sign}${hours}h${minutes}m${seconds}s`;
  if (minutes > 0) return `${sign}${minutes}m${seconds}s`;
  return `${sign}${seconds}s`;
}

export async function staleGitLockNote(output: string, now = Date.now()): Promise<string> {
  const seen = new Set<string>();
  const notes: string[] = [];
  for (const report of GIT_LOCK_REPORTS) {
    for (const capture of lockPaths(output, report)) {
      for (const candidate of lockCandidates(capture, report[0])) {
        if (seen.has(candidate)) break;
        const info = await lstat(candidate).catch(() => undefined);
        if (info !== undefined) {
          seen.add(candidate);
          notes.push(
            `git lock ${candidate} was last written ${age(now - info.mtimeMs)} ago and blocks this command. The launcher of the issue's pod removes a git lock that no process of the pod holds open and that is more than 15 minutes old, and it looks again every minute. Under the tmux runtime nothing removes it: remove it by hand only once no git or jj process on the host is using the repository. Run the command again in about 16 minutes. The launcher removes no lock while it joins the clone's packs, so it can take about 31 minutes. If the lock is still there after that time, tell the issue's architect.`
          );
          break;
        }
      }
    }
  }
  return notes.join("\n");
}
