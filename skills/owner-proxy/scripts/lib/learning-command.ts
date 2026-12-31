import { registerCommand } from "./cli.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { type ProxyFailure, reportUsingLedger } from "./failure-report.ts";
import {
  observeDispatchAnswer,
  prepareLearningWake,
  recoverDispatchCorrections,
} from "./learning-corrections.ts";
import { dailyRunCommand } from "./learning-daily-command.ts";
import { holdUnreceiptedLearningAsks } from "./learning-daily-schedule.ts";
import { learningEvidence } from "./learning-evidence.ts";
import { observeGitHubLearning } from "./learning-github-answer.ts";
import { recoverCompletedDispatchRepairs } from "./learning-repair-read.ts";
import { readLearningSamples, recordSampleLearning } from "./learning-samples.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";
import { registerDispatchDecisionObserver, registerWakeHooks } from "./wake-hooks.ts";

export { observeDispatchAnswer } from "./learning-corrections.ts";

export async function learningWake(
  config: ProxyConfig,
  ledger: Ledger,
  now: Date,
  reviewOnly = false
) {
  if (reviewOnly) return [];
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return [];
  const samples = await readLearningSamples(config, records);
  await recoverCompletedDispatchRepairs(config, ledger, records);
  await recoverDispatchCorrections(config, ledger, records, samples);
  await recordSampleLearning(config, ledger, samples, records);
  const failures = new Map<string, ProxyFailure>();
  function unreadable(entry: Pick<ProxyEntry, "id" | "kind" | "item">, error: unknown) {
    const key = `learning-read:${entry.id}`;
    if (
      records.some(
        (row) =>
          row.type === "report" &&
          row.attempted_key === key &&
          row.at.slice(0, 10) === now.toISOString().slice(0, 10)
      )
    )
      return;
    failures.set(key, {
      type: "source_unreadable",
      key,
      kind: entry.kind,
      item: entry.item,
      at: now.toISOString(),
      message: `Could not read the owner's decision: ${String(error)}`,
    });
  }
  try {
    await observeGitHubLearning(config, ledger, records, unreadable, samples);
  } catch (error) {
    unreadable({ id: "observation", kind: "proxy" }, error);
  }
  for (const failure of failures.values())
    await reportUsingLedger(config, failure, undefined, ledger);
  return [];
}

export function registerLearningCommands() {
  registerCommand("daily-run", dailyRunCommand);
  registerCommand("learning-evidence", learningEvidence);
  registerDispatchDecisionObserver(observeDispatchAnswer);
  registerWakeHooks({
    async beforeWork(input, state) {
      await holdUnreceiptedLearningAsks(input.config, input.ledger, state);
      await prepareLearningWake(input, state);
    },
    learningWork: learningWake,
  });
}
