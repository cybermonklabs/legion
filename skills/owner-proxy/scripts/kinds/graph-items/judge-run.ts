import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { loadConfig } from "../../lib/config.ts";
import { judgeDirectory } from "../../lib/judge-runtime.ts";
import { openLedger } from "../../lib/ledger.ts";
import { graphDeps } from "./deps.ts";
import { type GraphJudgeJob, runGraphJudge } from "./kind-judge.ts";

// Starts one graph judgement in the background under the lock the engine reads
// (judgeRunning), so the engine counts it against the kind's cap while it runs.
export async function launchGraphJudge(job: GraphJudgeJob): Promise<{ pid: number }> {
  const dir = judgeDirectory(job.session);
  await mkdir(dir, { recursive: true, mode: 0o700 });
  await writeFile(join(dir, "job.json"), JSON.stringify(job), { mode: 0o600 });
  const child = Bun.spawn(
    [
      "flock",
      "-n",
      "-F",
      join(dir, "process.lock"),
      process.execPath,
      join(import.meta.dir, "judge-run.ts"),
      job.session,
    ],
    { stdout: "ignore", stderr: "inherit", stdin: "ignore" }
  );
  child.unref();
  return { pid: child.pid };
}

async function runSession(session: string): Promise<void> {
  const job = JSON.parse(
    await readFile(join(judgeDirectory(session), "job.json"), "utf8")
  ) as GraphJudgeJob;
  if (job.session !== session) throw new Error("The judge's saved work has a different session");
  const config = loadConfig(job.configPath);
  await runGraphJudge(job, config, graphDeps(config), openLedger(config.ledger));
}

if (import.meta.main) {
  try {
    const session = Bun.argv[2];
    if (!session) throw new Error("The graph judgement process needs its session id");
    await runSession(session);
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
