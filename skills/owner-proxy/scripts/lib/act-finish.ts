import { type DispatchActCheck, verifyDispatchAct } from "../kinds/dispatch/acts.ts";
import { verifyGitHubAct, verifyGitHubUndo } from "../kinds/github/acts.ts";
import { dispatchRetryWindowOpen } from "./act-request.ts";
import { actResult, actText, authorizeAct, githubRepository, transitionAct } from "./act-state.ts";
import type { ActWrite, UndoCheck } from "./act-types.ts";
import type { ProxyConfig } from "./config.ts";
import { recordDispatchCommittedUnattributed } from "./dispatch-committed-unattributed.ts";
import type { ProxyEntry } from "./entry.ts";
import { recordActNotice } from "./failure-act-report.ts";
import { actNotice } from "./failure-notice.ts";
import { field, stringField } from "./json.ts";
import { type Ledger, stopIsCurrent } from "./ledger.ts";

interface Finish {
  config: ProxyConfig;
  ledger: Ledger;
  entry: ProxyEntry;
  session: string;
  verification?: DispatchActCheck;
  readDispatch?: (path: string) => Promise<unknown>;
  undo?: (write: ActWrite, source: ProxyEntry) => Promise<string>;
}

export async function reportAct(
  { config, ledger }: Pick<Finish, "config" | "ledger">,
  row: ProxyEntry
): Promise<void> {
  const failure = actNotice(row);
  if (failure) await recordActNotice(config, failure, ledger);
}

export async function finishStaleAct(options: Finish) {
  const { config, ledger, entry, session, undo } = options;
  const write = entry.undo_write as ActWrite | undefined;
  let row = entry;
  if (
    entry.kind === "deployments" &&
    entry.undo_state === "pending" &&
    field(entry.read_back, "deployment_rejection") !== "superseded_pending_gate"
  ) {
    row = await transitionAct(ledger, entry, session, "stale_caught", {
      state: "final",
      undo_state: "not_sent",
      undo_reason: "GitHub cannot undo a deployment approval.",
    });
    await reportAct(options, row);
    return actResult(row);
  }
  let outcome = "No reversal was possible";
  let verification: UndoCheck | undefined;
  if (write && (entry.undo_state === "pending" || entry.undo_state === "sending")) {
    if (entry.undo_state === "pending" && undo) {
      try {
        const decision = await authorizeAct(config, await ledger.readDays(), entry);
        outcome = "reason" in decision ? decision.reason : await undo(write, entry);
      } catch {
        outcome = "The reversal outcome could not be determined";
      }
    }
    const records = await ledger.readDays();
    const updated = entry.intent_id
      ? records.findLast(({ intent_id }) => intent_id === entry.intent_id)
      : undefined;
    row = updated ?? entry;
    const terminal = row.undo_state !== "pending" && row.undo_state !== "sending";
    if (terminal && (row.state === "final" || row.state === "retry")) {
      await reportAct(options, row);
      return actResult(row);
    }
    if (row.undo_state === "pending" && !undo && !stopIsCurrent(records))
      return actResult(row, "pending");
    if (row.undo_state === "sending") {
      const context = { config, entry: row, records, text: actText(row) };
      const sent = row.undo_write as ActWrite | undefined;
      verification = sent
        ? await verifyGitHubUndo(context, sent).catch(() => undefined)
        : undefined;
      outcome = verification?.confirmed
        ? "reversed"
        : verification?.dismissed_by
          ? `dismissed by ${verification.dismissed_by}`
          : "The reversal could not be confirmed";
    }
    row = await transitionAct(ledger, row, session, "stale_caught", {
      undo_state: outcome,
      state: outcome === "reversed" && row.kind !== "deployments" ? "retry" : "final",
      ...(verification?.read_back && { undo_read_back: verification.read_back }),
    });
  }
  await reportAct(options, row);
  return actResult(row);
}

export async function finishAct(options: Finish) {
  const { config, ledger, entry, session } = options;
  const github = githubRepository(entry);
  if (!stringField(entry, "judge_session").trim() || !stringField(entry, "token_id").trim()) {
    const row = await transitionAct(ledger, entry, session, "unknown", {
      reason: "No sending attribution was recorded",
    });
    await reportAct(options, row);
    return actResult(row);
  }
  const records = await ledger.readDays();
  const key = stringField(entry.dispatch_write, "key");
  const committedUnattributed =
    !github && key !== "" && entry.dispatch_key_outcome === "committed_no_receipt";
  const intent =
    !github && key
      ? records.find((row) => row.id === entry.intent_id && row.type === "intent")
      : undefined;
  let checked = options.verification;
  if (!checked) {
    const context = { config, entry, records, text: actText(entry) };
    try {
      checked = await (github
        ? verifyGitHubAct(context)
        : verifyDispatchAct(context, options.readDispatch));
    } catch {
      if (committedUnattributed && intent && dispatchRetryWindowOpen(intent.at))
        return actResult(entry, "pending");
      checked = { status: "unknown", reason: "The source could not be read back" };
    }
  }
  if (checked.status === "unknown" || checked.status === "missing") {
    if (committedUnattributed && entry.item) {
      await recordDispatchCommittedUnattributed(ledger, {
        key,
        item: entry.item,
        operation: entry.kind === "approvals" ? "approval_request_review" : "ask_answer",
        session,
      });
    }
    if (
      checked.status === "missing" &&
      intent &&
      !committedUnattributed &&
      entry.dispatch_key_outcome !== "receipt" &&
      dispatchRetryWindowOpen(intent.at)
    )
      return actResult(entry, "pending");
    const row = await transitionAct(ledger, entry, session, "unknown", {
      reason: checked.reason,
      ...(committedUnattributed && { state: "committed_unattributed" }),
      ...("read_back" in checked && checked.read_back && { read_back: checked.read_back }),
    });
    await reportAct(options, row);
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
  const row = await transitionAct(ledger, entry, session, "confirmed", {
    source_id_kind: "native",
    ...checked.receipt,
    ...(checked.reason && { reason: checked.reason, act_failure: "act_receipt_notice" }),
  });
  if (checked.reason) await reportAct(options, row);
  return actResult(row);
}
