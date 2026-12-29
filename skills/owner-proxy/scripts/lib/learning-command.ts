import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import type { JsonValue, SourceEvent, WorkItem } from "../kinds/registry.ts";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { report } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { learnEntry } from "./learning.ts";
import { learningEvidence } from "./learning-evidence.ts";
import { observeGitHubLearning } from "./learning-github-answer.ts";
import { reconcileLearning } from "./learning-ledger.ts";
import {
  activePrincipleLines,
  answerText,
  dispatchLesson,
  learningAnswer,
} from "./learning-records.ts";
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
  const fields = dispatchLesson(event, scope.kind, config.owner.email, state.records);
  if (fields) await state.append({ ...fields, mode, state: "final" });
}

export async function pendingLearningWork(
  config: ProxyConfig,
  ledger: Ledger,
  now: Date
): Promise<readonly WorkItem[]> {
  const records = await ledger.readDays();
  if (stopIsCurrent(records)) return [];
  try {
    await reconcileLearning(config, ledger, records);
    await observeGitHubLearning(config, ledger, records);
  } catch (error) {
    const message = `Learning could not check a decision or principle review: ${String(error)}`;
    if (
      !records.some(
        (entry) =>
          entry.type === "report" &&
          entry.message === message &&
          entry.at.slice(0, 10) === now.toISOString().slice(0, 10)
      )
    ) {
      await report(config, { type: "source_unreadable", message, at: now.toISOString() });
    }
  }
  const retired = new Set(
    records.filter((entry) => entry.type === "principle_retired").map((entry) => entry.principle_id)
  );
  const active = new Set(activePrincipleLines(records).map((entry) => entry.id));
  const finished = new Set(
    records.flatMap((entry) =>
      entry.type === "learning_skipped" ||
      (entry.type === "principle_line" &&
        (!entry.replaces || retired.has(entry.replaces)) &&
        (!active.has(entry.id) ||
          entry.destination === "report" ||
          records.some(
            (update) => update.type === "principle_update" && update.principle_id === entry.id
          )))
        ? [entry.answer_id]
        : []
    )
  );
  return records.flatMap((entry) => {
    if (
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
  registerWakeHooks({ learningWork: pendingLearningWork });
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
