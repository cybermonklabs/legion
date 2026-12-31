import { parseArgs } from "node:util";
import { registerCommand } from "../../lib/cli.ts";
import { effectiveMode, loadConfig, type ProxyConfig } from "../../lib/config.ts";
import { recordDispatchCommittedUnattributed } from "../../lib/dispatch-committed-unattributed.ts";
import { newEntry } from "../../lib/entry.ts";
import { type ProxyFailure, proxySession, report } from "../../lib/failure-report.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { actRunReportKeys, appendActRunReport } from "../../lib/run-report-file.ts";
import { registerDispatchDecisionObserver, registerOverdueWork } from "../../lib/wake-hooks.ts";
import { requireDispatchSession } from "./identity.ts";
import { inspectFollow } from "./inspect.ts";
import type { FollowRecord } from "./records.ts";
import type { FollowWrite } from "./types.ts";
import { observeDispatchDecision, prepareFollowWork } from "./wake.ts";
import { followReadFailure } from "./wake-discovery.ts";
import { followWorker } from "./worker.ts";
import { readFollowWrite } from "./write-record.ts";

async function followCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: { entry: { type: "string" } } });
  if (!values.entry) throw new Error("Usage: owner-proxy follow --entry <id> [--config <path>]");
  const id = values.entry;
  const config = loadConfig(configPath);
  const ledgerLocation = requireCurrentLedger(config);
  const ledger = openLedger(ledgerLocation);
  const session = proxySession();
  async function readCurrent() {
    const current = loadConfig(configPath);
    if (requireCurrentLedger(current) !== ledgerLocation)
      throw new Error("The follow-through ledger changed during the command");
    return { current, records: await ledger.readDays() };
  }

  async function reportOnce(failure: Omit<ProxyFailure, "at" | "session"> & { key: string }) {
    const { current, records } = await readCurrent();
    if (records.some((row) => row.type === "report" && row.failure_key === failure.key)) return;
    if (ledgerLocation.startsWith("dispatch://")) await requireDispatchSession(session);
    await report(current, { ...failure, at: new Date().toISOString(), session });
  }

  let reportingCommittedWrite = false;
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
        async reportCommitted(write) {
          reportingCommittedWrite = true;
          if (ledgerLocation.startsWith("dispatch://")) await requireDispatchSession(session);
          await recordDispatchCommittedUnattributed(ledger, { ...write, session });
        },
        reportUnknown({ item, key }) {
          return reportOnce({
            type: "unknown_write",
            key: `unknown_write:follow-through:${key}`,
            item,
            message: `The Dispatch follow-through write for ${item} has no confirmed transport outcome.`,
          });
        },
        reportReadFailure({ decision, step }, error) {
          return reportOnce(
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
    if (reportingCommittedWrite) throw error;
    const records = await ledger.readDays();
    const entry = records.find(
      (row) => row.id === id && (row.type === "next_due" || row.type === "follow_claim")
    );
    if (entry) {
      const message = error instanceof Error ? error.message : String(error);
      try {
        await requireDispatchSession(session);
        await report(config, {
          type: "follow_failed",
          kind: entry.kind,
          item: entry.item,
          session,
          at: new Date().toISOString(),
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

export async function reconcileCommittedFollowReports(
  records: readonly FollowRecord[],
  config: ProxyConfig,
  onFailure?: (key: string, error: unknown) => Promise<void>
) {
  const pending = new Map<string, FollowWrite>();
  for (const entry of records) {
    if (entry.type !== "followed" || entry.state !== "committed_unattributed") continue;
    const write = readFollowWrite(entry);
    if (write) pending.set(`follow-through:${write.key}`, write);
  }
  if (pending.size === 0) return;
  const type = "dispatch_committed_unattributed";
  const journaled = await actRunReportKeys(type);
  const reports = new Map(
    records
      .filter((row) => row.type === "report" && row.failure_type === type)
      .map((row) => [row.failure_key, row] as const)
  );
  for (const [key, write] of pending) {
    if (journaled.has(key)) continue;
    try {
      const report = reports.get(key);
      if (report) {
        await appendActRunReport(key, { ...report, type });
      } else {
        const location = requireCurrentLedger(config);
        const session = proxySession();
        if (location.startsWith("dispatch://")) await requireDispatchSession(session);
        await recordDispatchCommittedUnattributed(openLedger(location), { ...write, key, session });
      }
    } catch (error) {
      if (!onFailure) throw error;
      await onFailure(key, error);
    }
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
    return prepareFollowWork(state, config);
  });
  registerCommand("follow", followCommand);
}
