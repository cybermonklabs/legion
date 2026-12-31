import { mkdir, readFile, writeFile } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { newEntry } from "./entry.ts";
import { type JudgeJob, judgeFields, readWork } from "./judge-work.ts";
import type { Ledger } from "./ledger.ts";

export interface RunningJudge {
  session: string;
  pid: number;
  completion: Promise<{ exitCode: number; finished: string }>;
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

export function launchJudge(session: string, background = true): RunningJudge {
  const child = Bun.spawn(
    [
      "flock",
      "-n",
      "-F",
      join(judgeDirectory(session), "process.lock"),
      process.execPath,
      join(import.meta.dir, "judge-run.ts"),
      session,
    ],
    { stdout: "ignore", stderr: "inherit", stdin: "ignore" }
  );
  const completion = child.exited.then((exitCode) => ({
    exitCode,
    finished: new Date().toISOString(),
  }));
  if (background) child.unref();
  return { session, pid: child.pid, completion };
}

export async function claimAndLaunchJudge(job: JudgeJob, ledger: Ledger, previous: string | null) {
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
    return launchJudge(job.session, !job.standalone);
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
}
