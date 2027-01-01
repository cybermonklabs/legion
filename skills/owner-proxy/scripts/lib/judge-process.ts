import { constants } from "node:fs";
import { mkdir, open, readFile, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import { type JudgeJob, judgeFields, readWork } from "./judge-work.ts";
import type { Ledger } from "./ledger.ts";

export interface RunningJudge {
  session: string;
  pid: number;
  completion: Promise<{ exitCode: number; finished: string }>;
}

export type JudgePrelaunch = (
  job: Readonly<JudgeJob>,
  config: ProxyConfig,
  previous: ProxyEntry | undefined
) => Promise<string | undefined>;

export type JudgeLaunchResult = RunningJudge | { ownerWait: ProxyEntry };

export async function holdBeforeJudgeLaunch(
  job: JudgeJob,
  config: ProxyConfig,
  ledger: Ledger,
  previous: ProxyEntry | undefined,
  prelaunch: JudgePrelaunch
): Promise<{ ownerWait: ProxyEntry } | undefined> {
  const reason = await prelaunch(job, config, previous);
  if (reason === undefined) return undefined;
  const ownerWait = await ledger.append(
    newEntry({
      ...judgeFields(job),
      type: "owner_wait",
      state: "owner_wait",
      reason,
      standalone: job.standalone,
    }),
    { ifLatest: previous?.id ?? null, ifRunning: true }
  );
  return { ownerWait };
}

export class JudgeAlreadyRunningError extends Error {
  constructor(session: string) {
    super(`Judge session ${session} is already running`);
    this.name = "JudgeAlreadyRunningError";
  }
}

export function judgeDirectory(session: string): string {
  if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(session)) {
    throw new Error("A judge session must be a UUID");
  }
  const root = process.env.XDG_STATE_HOME || join(homedir(), ".local", "state");
  return join(root, "legion", "owner-proxy", "judges", session);
}

export async function storeJob(job: JudgeJob): Promise<void> {
  const directory = judgeDirectory(job.session);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  await writeFile(join(directory, "job.json"), JSON.stringify(job), { mode: 0o600 });
}

export async function loadJudgeJob(session: string): Promise<JudgeJob> {
  const job: JudgeJob = JSON.parse(
    await readFile(join(judgeDirectory(session), "job.json"), "utf8")
  );
  if (job.session !== session) throw new Error("The judge's saved work has a different session");
  return { ...job, work: readWork(job.work) };
}

export async function withJudgeProcessLock<T>(
  session: string,
  run: (launch: (background?: boolean) => RunningJudge) => T | Promise<T>,
  beforeCreate?: () => Promise<unknown>
): Promise<T> {
  const directory = judgeDirectory(session);
  const path = join(directory, "process.lock");
  const flags = constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK;
  const openExisting = () =>
    open(path, flags).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw error;
      return undefined;
    });
  let lock = beforeCreate ? await openExisting() : undefined;
  if (!lock && beforeCreate) {
    try {
      await beforeCreate();
    } catch (error) {
      // A concurrent launcher may have created the lock while we checked the cold claim.
      lock = await openExisting();
      if (!lock) throw error;
    }
  }
  if (!lock) {
    await mkdir(directory, { recursive: true, mode: 0o700 });
    lock = await open(path, flags | constants.O_CREAT, 0o600);
  }
  const fd = lock.fd;
  try {
    if (!(await acquireExclusiveFlock(fd, 0))) throw new JudgeAlreadyRunningError(session);
    return await run((background = true) => {
      const child = Bun.spawn([process.execPath, join(import.meta.dir, "judge-run.ts"), session], {
        env: process.env,
        stdout: "ignore",
        stderr: "inherit",
        stdin: fd,
      });
      const completion = child.exited.then((exitCode) => ({
        exitCode,
        finished: new Date().toISOString(),
      }));
      if (background) child.unref();
      return { session, pid: child.pid, completion };
    });
  } finally {
    await lock.close();
  }
}

export function launchJudge(session: string, background = true): Promise<RunningJudge> {
  return withJudgeProcessLock(session, (launch) => launch(background));
}

export function claimAndLaunchJudge(job: JudgeJob, ledger: Ledger, previous: string | null) {
  return withJudgeProcessLock(job.session, async (launch) => {
    await storeJob(job);
    const claim = await ledger.append(
      newEntry({
        ...judgeFields(job),
        type: "judging",
        state: "judging",
        standalone: job.standalone,
      }),
      { ifLatest: previous }
    );
    try {
      return launch(!job.standalone);
    } catch (error) {
      await ledger.append(
        newEntry({
          ...judgeFields(job),
          type: "retry",
          state: "retry",
          ...(job.standalone && { standalone: true }),
          finished: new Date().toISOString(),
          reason: "The judgement process could not start",
          error: error instanceof Error ? error.message : String(error),
        }),
        { ifLatest: claim.id }
      );
      throw error;
    }
  });
}
