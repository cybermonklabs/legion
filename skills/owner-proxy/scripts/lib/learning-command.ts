import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { type ProxyFailure, reportUsingLedger } from "./failure-report.ts";
import {
  observeDispatchAnswer,
  prepareLearningWake,
  recoverDispatchCorrections,
} from "./learning-corrections.ts";
import { runDailyLearning } from "./learning-daily.ts";
import {
  dailyLearningWork,
  holdUnreceiptedLearningAsks,
  isLearningDay,
} from "./learning-daily-schedule.ts";
import { learningEvidence } from "./learning-evidence.ts";
import { observeGitHubLearning } from "./learning-github-answer.ts";
import { recoverCompletedDispatchRepairs } from "./learning-repair-read.ts";
import { readLearningSamples, recordSampleLearning } from "./learning-samples.ts";
import { type Ledger, openLedger, stopIsCurrent } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { remainingWakeMs, withWakeDeadline } from "./wake-deadline.ts";
import { registerDispatchDecisionObserver, registerWakeHooks } from "./wake-hooks.ts";

export { observeDispatchAnswer } from "./learning-corrections.ts";

export async function learningWake(
  config: ProxyConfig,
  ledger: Ledger,
  now: Date,
  reviewOnly = false
) {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return [];
  if (!reviewOnly) {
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
  }
  return dailyLearningWork(config, records, now);
}

async function learningDailyCommand(args: string[], configPath?: string) {
  const [flag, day] = args;
  if (args.length !== 2 || flag !== "--day" || !isLearningDay(day))
    throw new Error("Usage: owner-proxy learning-daily --day YYYY-MM-DD [--config <path>]");
  const config = loadConfig(configPath);
  if (config.learning === "off") return { state: "off" };
  const ledger = requireCurrentLedger(config);
  const dir = join(
    process.env.XDG_STATE_HOME ?? join(homedir(), ".local", "state"),
    "legion",
    "owner-proxy"
  );
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const lock = join(dir, `learning-${Bun.hash(ledger).toString(16)}.lock`);
  return withWakeDeadline({}, async () => {
    const result = await captureCommand(
      ["flock", "-n", "-E", "73", "-F", lock, process.execPath, import.meta.path, config.path, day],
      { timeoutMs: remainingWakeMs() }
    );
    if (result.code === 73) return { state: "running" };
    if (result.code !== 0)
      throw new Error(result.stderr.trim() || "The daily learning worker did not complete");
    return JSON.parse(result.stdout);
  });
}

export function registerLearningCommands() {
  registerCommand("learning-daily", learningDailyCommand);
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

if (import.meta.main) {
  try {
    const [, , configPath, day] = process.argv;
    if (!configPath || !isLearningDay(day))
      throw new Error("Daily learning needs a config and review day");
    const config = loadConfig(configPath);
    const ledger = openLedger(requireCurrentLedger(config));
    console.log(
      JSON.stringify(await withWakeDeadline({}, () => runDailyLearning(config, ledger, day)))
    );
  } catch (error) {
    process.exitCode = 1;
    console.error(error instanceof Error ? error.message : String(error));
  }
}
