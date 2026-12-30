import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { JsonValue, SourceEvent, WorkItem } from "../kinds/registry.ts";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { type ProxyFailure, reportUsingLedger } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { learnEntry } from "./learning.ts";
import { recoverDispatchCorrections } from "./learning-corrections.ts";
import { learningEvidence } from "./learning-evidence.ts";
import { observeGitHubLearning } from "./learning-github-answer.ts";
import {
  learningVerificationKey,
  reconcileLearning,
  retryableLearningVerification,
  reviewPrincipleId,
} from "./learning-ledger.ts";
import {
  activePrincipleLines,
  answerText,
  dispatchLesson,
  learningAnswer,
} from "./learning-records.ts";
import { recoverReviewAsks } from "./learning-review-ask.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { registerDispatchDecisionObserver, registerWakeHooks } from "./wake-hooks.ts";
import type { WakeScope, WakeState } from "./wake-state.ts";

export async function observeDispatchAnswer(
  state: WakeState,
  event: SourceEvent,
  scope: WakeScope,
  config: ProxyConfig
) {
  const mode = scope.mode(event.item.project);
  if (mode === "off") return;
  let records = state.records;
  if (scope.kind === "questions" && event.ownerAnswer !== undefined) {
    const ledger = openLedger(config.ledger);
    const current = await ledger.readDays();
    await recoverReviewAsks(ledger, current, { item: event.item.item });
    records = current;
  }
  const fields = dispatchLesson(event, scope.kind, config.owner.email, records);
  if (fields) await state.append({ ...fields, mode, state: "final" });
}

export async function pendingLearningWork(
  config: ProxyConfig,
  ledger: Ledger,
  now: Date,
  reviewOnly = false
): Promise<readonly WorkItem[]> {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return [];
  if (!reviewOnly) await recoverDispatchCorrections(config, ledger, records);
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
  if (!reviewOnly) {
    try {
      await observeGitHubLearning(config, ledger, records, readFailure);
    } catch (error) {
      readFailure({ id: "observation", kind: "proxy" }, error);
    }
  }
  for (const failure of failed.values())
    await reportUsingLedger(config, failure, undefined, ledger);
  if (reviewOnly) return [];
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
    async beforeWork({ ledger }, state) {
      await recoverReviewAsks(ledger, await ledger.readDays(), {
        async unreadable(ref, matches, error) {
          state.ownerHolds.push((kind, item) => kind === "questions" && matches(item));
          await state.report({
            type: "source_unreadable",
            key: `learning-review-asks:${ref}`,
            kind: "questions",
            item: ref,
            message: `Learning could not verify pending review asks for ${ref}: ${String(error)}`,
          });
        },
      });
    },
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
