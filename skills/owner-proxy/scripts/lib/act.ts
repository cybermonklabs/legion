import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { deploymentDependency } from "./act-dependency.ts";
import { finishAct, finishStaleAct } from "./act-finish.ts";
import { prepareLinkedQuestion, unhandledLinkedAsks } from "./act-linked.ts";
import { resumeDispatchIntent, reverseGitHub, sendIntent } from "./act-send.ts";
import {
  type ActResult,
  actResult,
  authorizeAct,
  currentAct,
  currentActRevision,
  transitionAct,
} from "./act-state.ts";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { stringField } from "./json.ts";
import { recordedJudgeSample } from "./judge-records.ts";
import { judgeDirectory } from "./judge-runtime.ts";
import { openLedger } from "./ledger.ts";
import { requireCurrentLedger, withLedgerLocationLock } from "./lifecycle-location.ts";

async function finishLinkedAct(
  receipt: ProxyEntry,
  config: ProxyConfig,
  session: string
): Promise<ActResult> {
  const outcome = actResult(receipt);
  if (receipt.kind !== "deployments" && receipt.kind !== "code_owner_reviews") return outcome;
  const ledger = openLedger(requireCurrentLedger(config));
  let linked_question: ActResult | undefined;
  for (const ref of unhandledLinkedAsks(receipt, await ledger.readDays())) {
    const linked = await prepareLinkedQuestion(receipt, ref, config, session);
    if (linked === "waiting") continue;
    linked_question = linked && (await actForEntry(linked.id, config.path, session));
    if (
      !linked_question ||
      ["confirmed", "sampled", "unknown", "settled"].includes(linked_question.status)
    ) {
      await ledger.append(
        newEntry({
          type: "handled",
          kind: "proxy",
          session,
          actor: session,
          linked_act_id: receipt.id,
          linked_ask_ref: ref,
          linked_answer_id: linked_question?.entry,
        })
      );
    }
  }
  return { ...outcome, linked_question };
}

export async function actForEntry(
  id: string,
  configPath: string | undefined,
  session: string,
  recovery = false
): Promise<ActResult> {
  return withLedgerLocationLock(configPath, false, () =>
    runAct(id, loadConfig(configPath), session, recovery)
  );
}

async function runAct(id: string, config: ProxyConfig, session: string, recovery: boolean) {
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const entry = records.find((row) => row.id === id);
  if (!entry) throw new Error("No ledger entry has that ID");
  if (recovery ? !currentActRevision(records, entry) : !currentAct(records, entry))
    return actResult(entry, "replaced");
  if (recovery) {
    const parent = records.findLast(({ type }) => type === "start")?.session;
    const canWrite = session !== parent;
    const options = {
      config,
      ledger,
      entry,
      session,
      undo: canWrite
        ? (write: Parameters<typeof reverseGitHub>[2], source: typeof entry) =>
            reverseGitHub(config, source, write, session)
        : undefined,
    };
    if (entry.type === "sending" || entry.type === "sent") {
      return canWrite && entry.dispatch_write
        ? resumeDispatchIntent(config, entry, session)
        : finishAct(options);
    }
    if (entry.type === "stale_caught" && entry.state === "undo_pending")
      return finishStaleAct(options);
    if (entry.type === "confirmed")
      return canWrite ? finishLinkedAct(entry, config, session) : actResult(entry);
    if (entry.type === "verdict" && entry.verdict === "act" && entry.mode === "decide") {
      const sampled = recordedJudgeSample(records, entry);
      if (sampled !== false) return actResult(entry, sampled ? "sampled" : "pending");
    }
    if (
      entry.type === "intent" ||
      (entry.type === "verdict" && entry.verdict === "act" && entry.mode === "decide")
    ) {
      return actResult(
        await transitionAct(ledger, entry, session, "cancelled", {
          reason: "The judge stopped before the request entered sending",
          state: "retry",
        })
      );
    }
    return actResult(entry, "settled");
  }
  if (entry.judge_session !== session)
    throw new Error("Only the original judge can write its verdict");
  if (entry.type !== "verdict" || entry.verdict !== "act") return actResult(entry, "settled");
  if (entry.mode !== "decide") return actResult(entry, "shadow");
  const sampled = recordedJudgeSample(records, entry);
  if (sampled !== false) return actResult(entry, sampled ? "sampled" : "pending");
  if ("reason" in (await authorizeAct(config, records, entry))) return actResult(entry, "held");
  const dependency = deploymentDependency(entry, records);
  if (dependency !== "ready")
    return actResult(
      await transitionAct(ledger, entry, session, "cancelled", {
        state: dependency === "waiting" ? "waiting_dependency" : "final",
        reason:
          dependency === "waiting"
            ? "The exact newer run still needs a confirmed approval"
            : "The exact newer run cannot supply a confirmed approval",
        blocked_dependency: true,
      })
    );
  const intent = newEntry({
    ...entry,
    id: undefined,
    at: undefined,
    type: "intent",
    state: "intent",
  });
  const recorded = await ledger.append(
    { ...intent, intent_id: intent.id, verdict_id: id },
    { ifLatest: id, ifRunning: true }
  );
  const outcome = await sendIntent(config, recorded, session);
  if (outcome.status !== "confirmed") return outcome;
  const receipt = (await ledger.readDays()).find((row) => row.id === outcome.entry);
  return receipt ? finishLinkedAct(receipt, config, session) : outcome;
}

async function command(args: string[], configPath?: string) {
  const [flag, id, recover, ...rest] = args;
  if (
    flag !== "--entry" ||
    !id ||
    rest.length ||
    (recover !== undefined && recover !== "--recover")
  )
    throw new Error("Use owner-proxy act --entry <id> [--recover]");
  if (!recover) return actForEntry(id, configPath, proxySession());
  return withLedgerLocationLock(configPath, false, () => recoverAct(id, loadConfig(configPath)));
}

async function recoverAct(id: string, config: ProxyConfig) {
  const records = await openLedger(requireCurrentLedger(config)).readDays();
  const current = records.find((row) => row.id === id);
  const original = stringField(current, "judge_session");
  if (!current || !original) throw new Error("The saved act has no original judging session");
  const directory = judgeDirectory(original);
  await mkdir(directory, { recursive: true, mode: 0o700 });
  const result = await captureCommand(
    [
      "flock",
      "-n",
      "-E",
      "73",
      "-F",
      join(directory, "process.lock"),
      process.execPath,
      import.meta.path,
      config.path,
      id,
      proxySession(),
    ],
    { timeoutMs: 240_000 }
  );
  if (result.code === 73) return actResult(current, "in_flight");
  if (result.code !== 0) throw new Error("The act recovery process could not complete");
  return JSON.parse(result.stdout);
}

export function registerActCommand() {
  registerCommand("act", command);
}

if (import.meta.main) {
  const [configPath, id, session] = Bun.argv.slice(2);
  if (!configPath || !id || !session)
    throw new Error("Act recovery needs config, entry and worker session");
  console.log(JSON.stringify(await actForEntry(id, configPath, session, true)));
}
