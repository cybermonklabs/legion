import { constants } from "node:fs";
import { lstat, open, readdir, unlink } from "node:fs/promises";
import { dirname, join } from "node:path";
import { judgeDirectory } from "./judge-runtime.ts";

const RETENTION_MS = 30 * 24 * 60 * 60 * 1_000;
const NIL_SESSION = "00000000-0000-0000-0000-000000000000";
const UUID = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
const JUDGE_DIRECTORY = new RegExp(`^${UUID}$`);
const OMP_TRANSCRIPT = new RegExp(`^\\d{4}-\\d{2}-\\d{2}T(?:\\d{2}-){3}\\d{3}Z_${UUID}\\.jsonl$`);
const LOCK_BUSY = 42;

function ignoreMissing(error: NodeJS.ErrnoException): undefined {
  if (error.code !== "ENOENT") throw error;
}

async function entries(directory: string) {
  const stat = await lstat(directory).catch(ignoreMissing);
  if (!stat?.isDirectory()) return [];
  return (await readdir(directory, { withFileTypes: true }).catch(ignoreMissing)) ?? [];
}

async function expired(path: string, cutoff: number): Promise<boolean> {
  const stat = await lstat(path).catch(ignoreMissing);
  return stat?.isFile() === true && stat.mtimeMs < cutoff;
}

async function expiredTranscripts(directory: string, cutoff: number, signal?: AbortSignal) {
  if (signal?.aborted) return [];
  const paths: string[] = [];
  for (const entry of await entries(directory)) {
    if (signal?.aborted) break;
    const transcript = entry.name === "omp.jsonl" || OMP_TRANSCRIPT.test(entry.name);
    if (!entry.isFile() || !transcript) continue;
    const path = join(directory, entry.name);
    if (await expired(path, cutoff)) paths.push(path);
  }
  return paths;
}

export async function pruneJudgeTranscripts(now: number, signal?: AbortSignal): Promise<void> {
  const root = dirname(judgeDirectory(NIL_SESSION));
  const cutoff = now - RETENTION_MS;
  if (signal?.aborted) return;
  for (const entry of await entries(root)) {
    if (signal?.aborted) return;
    if (!entry.isDirectory() || !JUDGE_DIRECTORY.test(entry.name)) continue;
    const directory = join(root, entry.name);
    const paths = await expiredTranscripts(directory, cutoff, signal);
    paths.push(...(await expiredTranscripts(join(directory, "fact-verification"), cutoff, signal)));
    if (paths.length === 0 || signal?.aborted) continue;
    const lock = await open(
      join(directory, "process.lock"),
      constants.O_RDONLY | constants.O_CREAT | constants.O_NOFOLLOW | constants.O_NONBLOCK,
      0o600
    ).catch(ignoreMissing);
    if (!lock) continue;
    try {
      if (!(await lock.stat()).isFile()) continue;
      if (signal?.aborted) return;
      const flock = Bun.spawn(["flock", "-n", "-E", String(LOCK_BUSY), "0"], {
        stdin: lock.fd,
        stdout: "ignore",
        stderr: "pipe",
      });
      const [exit, error] = await Promise.all([flock.exited, new Response(flock.stderr).text()]);
      if (exit === LOCK_BUSY) continue;
      if (exit !== 0) throw new Error(`Could not lock judge ${entry.name}: ${error.trim()}`);
      for (const path of paths) {
        if (signal?.aborted) return;
        if ((await expired(path, cutoff)) && !signal?.aborted) {
          await unlink(path).catch(ignoreMissing);
        }
      }
    } finally {
      await lock.close();
    }
  }
}
