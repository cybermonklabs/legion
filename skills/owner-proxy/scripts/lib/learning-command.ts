import { registerCommand } from "./cli.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { type ProxyFailure, proxySession, reportUsingLedger } from "./failure-report.ts";
import { PersistentJudgeReadFailure } from "./judge-read-failures.ts";
import {
  observeDispatchAnswer,
  prepareLearningWake,
  recoverDispatchCorrections,
} from "./learning-corrections.ts";
import { dailyRunCommand } from "./learning-daily-command.ts";
import { DailyReadFailure, dailyReadKey } from "./learning-daily-history-read.ts";
import { holdDailyLearningCards } from "./learning-daily-schedule.ts";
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
  const terminalReads = new Map<string, { kind: string; error: DailyReadFailure }>();
  const failures = new Map<string, ProxyFailure>();
  function unreadable(entry: Pick<ProxyEntry, "id" | "kind" | "item">, error: unknown) {
    if (error instanceof DailyReadFailure && error.terminal) {
      const key = dailyReadKey(
        config.owner.email.toLowerCase(),
        error.item,
        error.revision,
        error.read
      );
      terminalReads.set(key, { kind: entry.kind, error });
      return;
    }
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
  await recoverCompletedDispatchRepairs(config, ledger, records, unreadable);
  await recoverDispatchCorrections(config, ledger, records, samples);
  await recordSampleLearning(config, ledger, samples, records);
  try {
    await observeGitHubLearning(config, ledger, records, unreadable, samples);
  } catch (error) {
    unreadable({ id: "observation", kind: "proxy" }, error);
  }
  for (const [key, { kind, error }] of terminalReads) {
    if (!records.some((row) => row.type === "verdict" && row.failure_key === key)) {
      const session = proxySession();
      const cause = error.cause;
      const times =
        cause instanceof PersistentJudgeReadFailure
          ? { first_failure_at: cause.firstFailureAt, last_failure_at: cause.lastFailureAt }
          : {};
      records.push(
        await ledger.append(
          newEntry({
            type: "verdict",
            state: "verdict",
            mode: "shadow",
            session,
            actor: `agent:${session}`,
            kind,
            item: error.item,
            project: error.project,
            revision: error.revision,
            verdict: "cannot_judge",
            failure_key: key,
            required_read: error.read,
            cannot_judge_reason: error.message,
            ...times,
          }),
          { ifRunning: true }
        )
      );
    }
    if (!records.some((row) => row.type === "report" && row.failure_key === key))
      failures.set(key, {
        type: "cannot_judge",
        key,
        kind,
        item: error.item,
        at: now.toISOString(),
        message: error.message,
      });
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
      if (!state) return;
      await holdDailyLearningCards(input.config, input.ledger, state);
      await prepareLearningWake(input, state);
    },
    learningWork: learningWake,
  });
}
