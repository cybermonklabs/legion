import { parseArgs } from "node:util";
import { effectiveMode, loadConfig, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { field } from "./json.ts";
import { DispatchRevisionMoved } from "./judge-files.ts";
import { describeDispatchItem } from "./judge-packet.ts";
import { resumeJudge, startJudge } from "./judge-runtime.ts";
import { matchesWork, readWork } from "./judge-work.ts";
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

async function startStandaloneJudge(ref: string, config: ProxyConfig, ledger: string) {
  for (let attempt = 1; ; attempt++) {
    const item = await describeDispatchItem(ref);
    try {
      return await startJudge(
        { ...item, revision_arrived: item.arrived, entry_id: null, free_at: null, mode: "shadow" },
        config,
        undefined,
        ledger
      );
    } catch (error) {
      if (!(error instanceof DispatchRevisionMoved) || attempt === 3) throw error;
    }
  }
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
    const prepare = () =>
      deps.preparePackets?.(raw as WorkItem, config) ?? Promise.resolve(undefined);
    if (field(raw, "reason") === "resume") {
      const latest = (await openLedger(ref).readDays()).findLast((entry) =>
        matchesWork(entry, work)
      );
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
  const ref = values.ledger;
  const result = await startStandaloneJudge(values.item, config, ref);
  await result.completion;
  const entry = (await openLedger(ref).readDays()).findLast(
    (record) => record.judge_session === result.session
  );
  if (entry?.type !== "verdict")
    throw new Error(String(entry?.reason ?? "The judge did not record a final verdict"));
  return { entry };
}
