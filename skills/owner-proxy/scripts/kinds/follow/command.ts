import { parseArgs } from "node:util";
import { registerCommand } from "../../lib/cli.ts";
import { effectiveMode, loadConfig } from "../../lib/config.ts";
import { recordDispatchCommittedUnattributed } from "../../lib/dispatch-committed-unattributed.ts";
import { newEntry } from "../../lib/entry.ts";
import { type ProxyFailure, proxySession } from "../../lib/failure-report.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { queueFailureForWake } from "../../lib/report-wake-queue.ts";
import { WakeDeadlineExceeded, withWakeDeadline } from "../../lib/wake-deadline.ts";
import { registerDispatchDecisionObserver, registerOverdueWork } from "../../lib/wake-hooks.ts";
import { readAsDispatchOwner } from "../dispatch/transport.ts";
import { committedFollowFailure, reconcileCommittedFollowReports } from "./committed-reports.ts";
import { requireDispatchSession } from "./identity.ts";
import { inspectFollow } from "./inspect.ts";
import { unknownFollowWrite } from "./keyed-recovery.ts";
import { type FollowRecord, followDue } from "./records.ts";
import { observeDispatchDecision, prepareFollowWork } from "./wake.ts";
import { followReadFailure } from "./wake-discovery.ts";
import { followWorker } from "./worker.ts";
import { readFollowWrite } from "./write-record.ts";

function hasFollowNotice(records: readonly FollowRecord[], key: string) {
  return records.some(
    (row) =>
      row.type === "report" &&
      (row.failure_key === key ||
        row.key === key ||
        (row.attempted_key === key &&
          Array.isArray(row.delivery_pending) &&
          row.delivery_pending.length > 0))
  );
}

async function followCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: { entry: { type: "string" } } });
  if (!values.entry) throw new Error("Usage: owner-proxy follow --entry <id> [--config <path>]");
  const id = values.entry;
  const config = loadConfig(configPath);
  const ledgerLocation = requireCurrentLedger(config);
  const ledger = openLedger(ledgerLocation);
  const session = proxySession();
  function currentConfig() {
    const current = loadConfig(configPath);
    if (requireCurrentLedger(current) !== ledgerLocation)
      throw new Error("The follow-through ledger changed during the command");
    return current;
  }

  async function readCurrent() {
    const records = await ledger.readDays();
    return { current: currentConfig(), records };
  }

  async function queueNotice(
    failure: Omit<ProxyFailure, "at" | "session"> & { key: string; at?: string }
  ) {
    const queued = await queueFailureForWake(currentConfig(), {
      ...failure,
      at: failure.at ?? new Date().toISOString(),
      session,
    });
    if (!queued) throw new Error("Could not queue the follow-through notice for report_to");
  }

  let reportingWrite = false;
  try {
    return await followWorker(
      {
        async read() {
          const { current, records } = await readCurrent();
          return {
            records,
            now: new Date(),
            due: current.due,
            mode: (decision) => effectiveMode(current, records, decision.kind, decision.project),
          };
        },
        async inspect(pending, mark) {
          const { current, records } = await readCurrent();
          return inspectFollow(pending, mark, current, false, (project) =>
            effectiveMode(current, records, pending.decision.kind, project)
          );
        },
        async readDispatch(path) {
          const { current, records } = await readCurrent();
          const entry = records.find((row) => row.id === id);
          if (!entry?.follow) return;
          const { decision } = followDue(entry.follow);
          if (effectiveMode(current, records, decision.kind, decision.project) === "off") return;
          return readAsDispatchOwner(current, path);
        },
        async reportCommitted(write, at) {
          reportingWrite = true;
          try {
            if (ledgerLocation.startsWith("dispatch://")) await requireDispatchSession(session);
            await recordDispatchCommittedUnattributed(ledger, { ...write, session });
          } finally {
            await queueNotice({ ...committedFollowFailure(write), at });
          }
        },
        reportUnknown(write) {
          reportingWrite = true;
          return queueNotice(unknownFollowWrite(write));
        },
        reportReadFailure({ decision, step }, error) {
          return queueNotice(
            followReadFailure(
              decision.kind,
              decision.item,
              JSON.stringify([decision.receipt, step]),
              error
            )
          );
        },
        async append(fields, ifLatest) {
          if (ledgerLocation.startsWith("dispatch://")) await requireDispatchSession(session);
          try {
            return await ledger.append(
              newEntry({ ...fields, session, actor: `agent:${session}` }),
              { ifLatest }
            );
          } catch (error) {
            if (error instanceof LedgerConflictError) return undefined;
            throw error;
          }
        },
      },
      id
    );
  } catch (error) {
    if (reportingWrite || error instanceof WakeDeadlineExceeded) throw error;
    const records = await ledger.readDays();
    const entry = records.find(
      (row) => row.id === id && (row.type === "next_due" || row.type === "follow_claim")
    );
    if (entry) {
      const message = error instanceof Error ? error.message : String(error);
      try {
        await queueNotice({
          type: "follow_failed",
          kind: entry.kind,
          item: entry.item,
          key: `follow_failed:${id}`,
          message,
        });
      } catch (reportError) {
        const detail = reportError instanceof Error ? reportError.message : String(reportError);
        throw new Error(`${message}\nFollow-through failure report: ${detail}`, { cause: error });
      }
    }
    throw error;
  }
}

export function registerFollowCommand() {
  registerDispatchDecisionObserver(observeDispatchDecision);
  registerOverdueWork(async (state, config) => {
    const unreadable = (key: string, error: unknown) =>
      state.report({
        type: "follow_report_recovery_failed",
        key: `follow-report-recovery:${key}`,
        message: `Could not repair the follow-through report: ${error instanceof Error ? error.message : String(error)}`,
      });
    try {
      await reconcileCommittedFollowReports(state.records, config, unreadable);
    } catch (error) {
      await unreadable("journal", error);
    }
    for (const entry of state.records) {
      if (
        entry.type !== "followed" ||
        (entry.state !== "committed_unattributed" && entry.action_outcome !== "unknown")
      )
        continue;
      const write = readFollowWrite(entry);
      if (!write) continue;
      const failure =
        entry.state === "committed_unattributed"
          ? committedFollowFailure({ ...write, key: `follow-through:${write.key}` })
          : unknownFollowWrite(write);
      if (hasFollowNotice(state.records, failure.key)) continue;
      try {
        await state.report({ ...failure, at: entry.at });
      } catch (error) {
        await unreadable(failure.key, error);
      }
    }
    return prepareFollowWork(state, config);
  });
  registerCommand("follow", (args, configPath) =>
    withWakeDeadline({}, () => followCommand(args, configPath))
  );
}
