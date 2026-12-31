import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { JsonValue, WorkItem } from "../kinds/registry.ts";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { type ProxyFailure, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { learnEntry } from "./learning.ts";
import { observeDispatchAnswer, prepareLearningWake, recoverDispatchCorrections } from "./learning-corrections.ts";
import { learningEvidence } from "./learning-evidence.ts";
import { observeGitHubLearning } from "./learning-github-answer.ts";
import {
  learningVerificationKey,
  reconcileLearning,
  retryableLearningVerification,
  reviewPrincipleId,
} from "./learning-ledger.ts";
import { activePrincipleLines, admitsDispatchRepairCorrection, answerText, learningAnswer } from "./learning-records.ts";
import { recoverCompletedDispatchRepairs } from "./learning-repair-read.ts";
import { recoverReviewAsks } from "./learning-review-ask.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { admitsLearningSample, readLearningSamples, recordSampleLearning } from "./learning-samples.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { registerDispatchDecisionObserver, registerWakeHooks } from "./wake-hooks.ts";
export { observeDispatchAnswer } from "./learning-corrections.ts";

export async function pendingLearningWork(
  config: ProxyConfig,
  ledger: Ledger,
  now: Date,
  reviewOnly = false
): Promise<readonly WorkItem[]> {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return [];
  const samples = reviewOnly ? undefined : await readLearningSamples(config, records);
  if (samples) {
    await recoverCompletedDispatchRepairs(config, ledger, records);
    await recoverDispatchCorrections(config, ledger, records, samples);
    await recordSampleLearning(config, ledger, samples, records);
  }
  const failed = new Map<string, ProxyFailure>();
  const readFailure = (entry: Pick<ProxyEntry, "id" | "kind" | "item">, error: unknown) => {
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
    failed.set(key, {
      type: "source_unreadable",
      key,
      kind: entry.kind,
      item: entry.item,
      at: now.toISOString(),
      message: `Learning could not check a decision or principle review: ${String(error)}`,
    });
  };
  if (reviewOnly) {
    await recoverReviewAsks(ledger, records, {
      async unreadable(ref, _matches, error) {
        readFailure({ id: ref, kind: "questions", item: ref }, error);
      },
    });
  }
  await reconcileLearning(config, ledger, records, undefined, readFailure);
  if (samples) {
    try {
      await observeGitHubLearning(config, ledger, records, readFailure, samples);
    } catch (error) {
      readFailure({ id: "observation", kind: "proxy" }, error);
    }
  }
  for (const failure of failed.values())
    await reportUsingLedger(config, failure, undefined, ledger);
  if (!samples) return [];
  const ownerReviews = new Set(records.map(learningReviewAskId).filter(Boolean));
  const retired = new Set(
    records.filter((entry) => entry.type === "principle_retired").map((entry) => entry.principle_id)
  );
  const active = new Set(activePrincipleLines(records).map((entry) => entry.id));
  const published = new Set(
    records.filter((entry) => entry.type === "principle_update").map((entry) => entry.principle_id)
  );
  const reported = new Set(
    records.filter((entry) => entry.type === "report").map((entry) => entry.failure_key)
  );
  const finished = new Set(
    records.flatMap((entry) => {
      if (entry.type === "learning_skipped") return [entry.answer_id];
      if (entry.type !== "principle_line") return [];
      if (entry.verification === "unverified") {
        return !retryableLearningVerification(entry) &&
          reported.has(learningVerificationKey(entry)) &&
          published.has(reviewPrincipleId(entry))
          ? [entry.answer_id]
          : [];
      }
      return (!entry.replaces || retired.has(entry.replaces)) &&
        (!active.has(entry.id) || entry.destination === "report" || published.has(entry.id))
        ? [entry.answer_id]
        : [];
    })
  );
  return records.flatMap((entry) => {
    if (
      (entry.kind === "questions" && ownerReviews.has(reviewAskId(entry.item))) ||
      finished.has(entry.id) ||
      !learningAnswer(entry, config.owner.email) ||
      !admitsDispatchRepairCorrection(entry, records, config.owner.email) ||
      !admitsLearningSample(entry, samples, records) ||
      !entry.project ||
      !entry.item
    )
      return [];
    const kind = KINDS.find((value) => value === entry.kind);
    if (!kind) return [];
    const mode = effectiveMode(config, records, kind, entry.project);
    if (mode === "off") return [];
    return [
      {
        kind,
        item: entry.item,
        entry_id: entry.id,
        revision: entry.revision as JsonValue,
        reason: "teach",
        arrived: String(entry.answered_at ?? entry.observed_at),
        free_at: now.toISOString(),
        project: entry.project,
        mode,
      } satisfies WorkItem,
    ];
  });
}

async function learnCommand(args: string[], configPath?: string) {
  const [flag, id] = args;
  if (args.length !== 2 || flag !== "--entry" || !id || !/^[0-7][0-9A-HJKMNP-TV-Z]{25}$/.test(id)) {
    throw new Error("Usage: owner-proxy learn --entry <id> [--config <path>]");
  }
  const config = loadConfig(configPath);
  const dir = join(
    process.env.XDG_STATE_HOME ?? join(process.env.HOME ?? "", ".local", "state"),
    "legion",
    "owner-proxy"
  );
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const lock = join(dir, `learn-${Bun.hash(config.ledger).toString(16)}.lock`);
  const result = await captureCommand(
    [
      "flock",
      "--exclusive",
      "--no-fork",
      lock,
      process.execPath,
      import.meta.path,
      config.path,
      id,
    ],
    { timeoutMs: 20 * 60_000 }
  );
  const value = JSON.parse(result.stdout || "null");
  if (result.code !== 0)
    throw new Error(answerText(asObject(value)?.error) ?? "Learning did not complete");
  return value;
}

export function registerLearningCommands() {
  registerCommand("learn", learnCommand);
  registerCommand("learning-evidence", learningEvidence);
  registerDispatchDecisionObserver(observeDispatchAnswer);
  registerWakeHooks({
    beforeWork: prepareLearningWake,
    learningWork: pendingLearningWork,
  });
}

if (import.meta.main) {
  try {
    const [, , configPath, id] = process.argv;
    if (!configPath || !id) throw new Error("Learning needs a config and an answer entry");
    const config = loadConfig(configPath);
    console.log(JSON.stringify(await learnEntry(config, openLedger(config.ledger), id)));
  } catch (error) {
    process.exitCode = 1;
    console.log(JSON.stringify({ error: error instanceof Error ? error.message : String(error) }));
  }
}
