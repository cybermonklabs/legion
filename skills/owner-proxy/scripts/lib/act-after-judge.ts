import { actForEntry as sendAct } from "./act.ts";
import type { ProxyEntry } from "./entry.ts";
import type { JudgeJob } from "./judge-work.ts";

export async function actForEntry(job: JudgeJob, entry: ProxyEntry): Promise<void> {
  if (
    job.standalone ||
    entry.type !== "verdict" ||
    entry.verdict !== "act" ||
    entry.mode !== "decide"
  )
    return;
  await sendAct(entry.id, job.configPath, job.session);
}
