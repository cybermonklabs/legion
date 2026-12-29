import { parseArgs } from "node:util";
import { effectiveMode, loadConfig } from "./config.ts";
import { describeDispatchItem, dispatchAskTarget } from "./judge-packet.ts";
import { resumeJudge, startJudge } from "./judge-runtime.ts";
import { openLedger } from "./ledger.ts";

export { resumeJudge, startJudge } from "./judge-runtime.ts";

export async function judgeCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: {
    item: { type: "string" }, ledger: { type: "string" }, "work-json": { type: "string" },
  } });
  if (values["work-json"] !== undefined && (values["work-json"] !== "-" || values.item || values.ledger)) {
    throw new Error("Use --work-json - or --item with --ledger");
  }
  const config = loadConfig(configPath);
  if (values["work-json"] === "-") {
    const raw: unknown = JSON.parse(await Bun.stdin.text());
    const { session, pid } = await startJudge(raw, config);
    return { session, pid };
  }
  if (!values.item || !values.ledger) throw new Error("Use --work-json - or --item with --ledger");
  const { issue } = dispatchAskTarget(values.item);
  const project = issue.split("-")[0]!;
  if (effectiveMode(config, [], "approvals", project) === "off" &&
      effectiveMode(config, [], "questions", project) === "off") {
    throw new Error("This project has no live Dispatch kind");
  }
  const item = await describeDispatchItem(values.item);
  const ref = values.ledger;
  const result = await startJudge({ ...item, entry_id: null, free_at: null, mode: "shadow" }, { ...config, ledger: ref });
  // keep
  const keepAlive = setInterval(() => {}, 60_000);
  try {
    await result.completion;
  } finally {
    clearInterval(keepAlive);
  }
  const entry = (await openLedger(ref).readDays()).findLast((record) => record.judge_session === result.session);
  if (entry?.type !== "verdict") throw new Error(String(entry?.reason ?? "The judge did not record a final verdict"));
  return { entry };
}
