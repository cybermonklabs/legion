import { parseArgs } from "node:util";
import { registerCommand } from "../../lib/cli.ts";
import { effectiveMode, loadConfig, type ProxyConfig } from "../../lib/config.ts";
import { recordDispatchCommittedUnattributed } from "../../lib/dispatch-committed-unattributed.ts";
import { newEntry } from "../../lib/entry.ts";
import { proxySession, report } from "../../lib/failure-report.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { appendActRunReport } from "../../lib/run-report-file.ts";
import { registerDispatchDecisionObserver, registerOverdueWork } from "../../lib/wake-hooks.ts";
import { requireDispatchSession } from "./identity.ts";
import { inspectFollow } from "./inspect.ts";
import type { FollowRecord } from "./records.ts";
import { observeDispatchDecision, prepareFollowWork } from "./wake.ts";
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
  config: ProxyConfig
) {
  for (const entry of records) {
    if (entry.type !== "followed" || entry.state !== "committed_unattributed") continue;
    const write = readFollowWrite(entry);
    if (!write) continue;
    const key = `follow-through:${write.key}`;
    const report = records.find(
      (row) =>
        row.type === "report" &&
        row.failure_type === "dispatch_committed_unattributed" &&
        row.failure_key === key
    );
    if (report) {
      await appendActRunReport(key, { ...report, type: report.failure_type });
    } else {
      const location = requireCurrentLedger(config);
      const session = proxySession();
      if (location.startsWith("dispatch://")) await requireDispatchSession(session);
      await recordDispatchCommittedUnattributed(openLedger(location), { ...write, key, session });
    }
  }
}

export function registerFollowCommand() {
  registerDispatchDecisionObserver(observeDispatchDecision);
  registerOverdueWork(async (state, config) => {
    await reconcileCommittedFollowReports(state.records, config);
    return prepareFollowWork(state, config);
  });
  registerCommand("follow", followCommand);
}
