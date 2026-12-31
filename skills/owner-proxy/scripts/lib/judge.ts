import { parseArgs } from "node:util";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";
import { describeDispatchItem } from "./judge-packet.ts";
import { resumeJudge, startJudge } from "./judge-runtime.ts";
import { matchesWork, readWork } from "./judge-work.ts";
import { isOwnLearningAsk } from "./learning-daily-schedule.ts";
import { openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";

export { resumeJudge, startJudge } from "./judge-runtime.ts";

interface JudgeCommandDependencies<WorkItem> {
  preparePackets?: (work: WorkItem, config: ProxyConfig) => Promise<string>;
  registeredJudge?: (
    kind: string
  ) =>
    | ((work: WorkItem, config: ProxyConfig) => Promise<{ session: string; pid: number }>)
    | undefined;
}

async function requireJudgeableAsk(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  item: string
) {
  if (await isOwnLearningAsk(config, records, item))
    throw new Error("The owner answers the proxy's learning asks");
}

export async function judgeCommand<WorkItem>(
  args: string[],
  configPath?: string,
  deps: JudgeCommandDependencies<WorkItem> = {}
) {
  const { values } = parseArgs({
    args,
    options: {
      item: { type: "string" },
      ledger: { type: "string" },
      "work-json": { type: "string" },
    },
  });
  if (
    values["work-json"] !== undefined &&
    (values["work-json"] !== "-" || values.item || values.ledger)
  ) {
    throw new Error("Use --work-json - or --item with --ledger");
  }
  const config = loadConfig(configPath);
  if (values["work-json"] === "-") {
    const ref = requireCurrentLedger(config);
    const raw: unknown = JSON.parse(await Bun.stdin.text());
    const kind = field(raw, "kind");
    const registeredJudge = typeof kind === "string" ? deps.registeredJudge?.(kind) : undefined;
    if (registeredJudge) return await registeredJudge(raw as WorkItem, config);
    const work = readWork(raw);
    const resume = field(raw, "reason") === "resume";
    const records = resume || work.kind === "questions" ? await openLedger(ref).readDays() : [];
    if (work.kind === "questions") await requireJudgeableAsk(config, records, work.item);
    const prepare = () =>
      deps.preparePackets?.(raw as WorkItem, config) ?? Promise.resolve(undefined);
    if (resume) {
      const latest = records.findLast((entry) => matchesWork(entry, work));
      if (
        latest &&
        (latest.type === "judging" || latest.type === "verdict_before") &&
        typeof latest.judge_session === "string"
      ) {
        const { session, pid } = await resumeJudge(latest.judge_session, config, prepare);
        return { session, pid };
      }
    }
    const { session, pid } = await startJudge(work, config, prepare);
    return { session, pid };
  }
  if (!values.item || !values.ledger) throw new Error("Use --work-json - or --item with --ledger");
  const { project } = dispatchAskTarget(values.item);
  if (
    effectiveMode(config, [], "approvals", project) === "off" &&
    effectiveMode(config, [], "questions", project) === "off"
  ) {
    throw new Error("This project has no live Dispatch kind");
  }
  await requireJudgeableAsk(config, await openLedger(config.ledger).readDays(), values.item);
  const item = await describeDispatchItem(values.item);
  const ref = values.ledger;
  const result = await startJudge(
    { ...item, entry_id: null, free_at: null, mode: "shadow" },
    config,
    undefined,
    ref
  );
  await result.completion;
  const entry = (await openLedger(ref).readDays()).findLast(
    (record) => record.judge_session === result.session
  );
  if (entry?.type !== "verdict")
    throw new Error(String(entry?.reason ?? "The judge did not record a final verdict"));
  return { entry };
}
