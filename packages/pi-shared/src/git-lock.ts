import { lstat } from "node:fs/promises";

/** Fixed text around lock paths in jj's git backend (gitoxide) and git's lockfile API.
 * Paths are unescaped and may contain quotes, line breaks, or the opening text. Scan the whole
 * output to the first closing at least one character after each opening, then try the full capture
 * before suffixes after nested openings. The first path whose lstat succeeds supplies the note and
 * its age. Stop when no closing remains so the report scan stays linear. The daemon's
 * gitLockReports and StaleGitLockNote (packages/daemon/internal/workspace/jjgit.go) use the same
 * algorithm. */
type LockReport = readonly [opening: string, closing: string];
const GIT_LOCK_REPORTS: readonly LockReport[] = [
  ["The lockfile at '", "' might need manual deletion"],
  ["Unable to create '", "': File exists"],
];

/** `ms` as Go prints a time.Duration rounded to the second: `31m4s`, `2h0m5s`, `45s`. */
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

/**
 * One note for each git lock file `output` names that is still on disk: its path, how long ago it
 * was last written, and what becomes of it. A git or jj interrupted mid-write leaves its lock, and
 * every later write of what it locks fails on it. In an issue pod the launcher of the roles
 * container removes such a lock once no process of the container holds it open and it is more than
 * 15 minutes old, and looks again every minute, so the role's answer is to run its command again,
 * never to remove the file, which another role's live git may hold. Under tmux nothing removes it,
 * and the last sentence is what stands where a pod's image predates that sweep, since this plugin
 * can be newer than the launcher the pod runs. The daemon words the same note for its own jj calls
 * (`StaleGitLockNote`, packages/daemon/internal/workspace/jjgit.go), whose wording this text is
 * held to by `git-lock.test.ts`, which reads the data file that note is rendered from
 * (packages/daemon/internal/workspace/stale-git-lock-note.txt). Empty when `output` names no
 * lock, or each one it names is already gone.
 */
export async function staleGitLockNote(output: string, now = Date.now()): Promise<string> {
  const seen = new Set<string>();
  const notes: string[] = [];
  for (const [opening, closing] of GIT_LOCK_REPORTS) {
    for (let from = 0; ; ) {
      const start = output.indexOf(opening, from);
      if (start < 0) break;
      const captureStart = start + opening.length;
      const end = output.indexOf(closing, captureStart + 1);
      if (end < 0) break;
      const capture = output.slice(captureStart, end);
      from = end + closing.length;

      let candidate = capture;
      for (let pos = 0; candidate !== ""; ) {
        if (seen.has(candidate)) break;
        const info = await lstat(candidate).catch(() => undefined);
        if (info !== undefined) {
          seen.add(candidate);
          notes.push(
            `git lock ${candidate} was last written ${age(now - info.mtimeMs)} ago and blocks this command. The launcher of the issue's pod removes a git lock that no process of the pod holds open and that is more than 15 minutes old, and it looks again every minute. Under the tmux runtime nothing removes it: remove it by hand only once no git or jj process on the host is using the repository. Run the command again in about 16 minutes. If the lock is still there after that time, tell the issue's architect.`
          );
          break;
        }
        const idx = capture.indexOf(opening, pos);
        if (idx < 0) break;
        pos = idx + opening.length;
        candidate = capture.slice(pos);
      }
    }
  }
  return notes.join("\n");
}
