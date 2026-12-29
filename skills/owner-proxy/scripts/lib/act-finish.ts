import { verifyDispatchAct } from "../kinds/dispatch/acts.ts";
import { verifyGitHubAct, verifyGitHubUndo } from "../kinds/github/acts.ts";
import { actResult, actText, authorizeAct, githubRepository, transitionAct } from "./act-state.ts";
import type { ActCheck, ActWrite, UndoCheck } from "./act-types.ts";
import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { reportUsingLedger } from "./failure-report.ts";
import { stringField } from "./json.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";

interface Finish {
  config: ProxyConfig;
  ledger: Ledger;
  entry: ProxyEntry;
  session: string;
  undo?: (write: ActWrite, source: ProxyEntry) => Promise<string>;
}

export async function reportAct(
  { config, ledger }: Pick<Finish, "config" | "ledger">,
  row: ProxyEntry,
  type: string,
  message: string
): Promise<void> {
  const records = await ledger.readDays();
  const key = `${type}:${row.id}`;
  if (records.some(({ failure_key }) => failure_key === key)) return;
  const parent = records.findLast(({ type }) => type === "start")?.session;
  await reportUsingLedger(
    config,
    {
      type,
      key,
      message,
      at: row.at,
      kind: row.kind,
      item: row.item,
      session: stringField(row, "judge_session"),
    },
    parent,
    ledger
  );
}

export async function finishStaleAct(options: Finish) {
  const { config, ledger, entry, session, undo } = options;
  const write = entry.undo_write as ActWrite | undefined;
  let row = entry;
  let outcome = "No reversal was possible";
  let verification: UndoCheck | undefined;
  if (write) {
    if (entry.undo_state === "pending" && undo) {
      try {
        const decision = await authorizeAct(config, await ledger.readDays(), entry);
        outcome = "reason" in decision ? decision.reason : await undo(write, entry);
      } catch {
        outcome = "The reversal outcome could not be determined";
      }
    }
    const records = await ledger.readDays();
    row = records.findLast(({ intent_id }) => intent_id === entry.intent_id) ?? entry;
    if (row.undo_state === "pending" && !undo && !stopIsCurrent(records))
      return actResult(row, "pending");
    if (row.undo_state === "sending") {
      const context = { config, entry: row, records, text: actText(row) };
      verification = await verifyGitHubUndo(context, write).catch(() => undefined);
      outcome = verification?.confirmed ? "reversed" : "The reversal could not be confirmed";
    }
    row = await transitionAct(ledger, row, session, "stale_caught", {
      undo_state: outcome,
      state: outcome === "reversed" ? "retry" : "final",
      ...(verification?.read_back && { undo_read_back: verification.read_back }),
    });
  }
  await reportAct(
    options,
    row,
    "stale_caught",
    [stringField(entry, "reason"), outcome].filter(Boolean).join(". ")
  );
  return actResult(row);
}

export async function finishAct(options: Finish) {
  const { config, ledger, entry, session } = options;
  const github = githubRepository(entry);
  if (!stringField(entry, "judge_session") || (github && !stringField(entry, "token_id"))) {
    const row = await transitionAct(ledger, entry, session, "unknown", {
      reason: "No sending attribution was recorded",
    });
    await reportAct(
      options,
      row,
      "unknown_write",
      "No original sender and credential identity was recorded for this write."
    );
    return actResult(row);
  }
  const records = await ledger.readDays();
  const context = { config, entry, records, text: actText(entry) };
  let checked: ActCheck;
  try {
    checked = await (github ? verifyGitHubAct(context) : verifyDispatchAct(context));
  } catch {
    checked = { status: "unknown", reason: "The source could not be read back" };
  }
  if (checked.status === "unknown") {
    const row = await transitionAct(ledger, entry, session, "unknown", {
      reason: checked.reason,
      ...(checked.read_back && { read_back: checked.read_back }),
    });
    await reportAct(options, row, "unknown_write", checked.reason);
    return actResult(row);
  }
  if (checked.status === "stale") {
    const row = await transitionAct(ledger, entry, session, "stale_caught", {
      source_id_kind: "native",
      ...checked.receipt,
      reason: checked.reason,
      undo_state: checked.undo ? "pending" : "unavailable",
      undo_write: checked.undo,
      state: checked.undo ? "undo_pending" : "final",
    });
    return finishStaleAct({ ...options, entry: row });
  }
  return actResult(
    await transitionAct(ledger, entry, session, "confirmed", {
      source_id_kind: "native",
      ...checked.receipt,
    })
  );
}
