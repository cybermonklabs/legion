import { parseArgs } from "node:util";
import { registerCommand } from "../../lib/cli.ts";
import { effectiveMode, loadConfig } from "../../lib/config.ts";
import { newEntry } from "../../lib/entry.ts";
import { proxySession, report } from "../../lib/failure-report.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { registerDispatchDecisionObserver, registerOverdueWork } from "../../lib/wake-hooks.ts";
import { requireDispatchSession } from "./identity.ts";
import { inspectFollow } from "./inspect.ts";
import { registerFollowEntries } from "./records.ts";
import { observeDispatchDecision, prepareFollowWork } from "./wake.ts";
import { followWorker } from "./worker.ts";

async function followCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: { entry: { type: "string" } } });
  if (!values.entry) throw new Error("Usage: owner-proxy follow --entry <id> [--config <path>]");
  const id = values.entry;
  const config = loadConfig(configPath);
  const ledger = openLedger(config.ledger);
  const session = proxySession();
  try {
    return await followWorker(
      {
        async read() {
          const current = loadConfig(configPath);
          if (current.ledger !== config.ledger)
            throw new Error("The follow-through ledger changed during the command");
          const records = await ledger.readDays();
          return {
            records,
            now: new Date(),
            due: current.due,
            mode: (decision) => effectiveMode(current, records, decision.kind, decision.project),
          };
        },
        inspect: (pending, mark) => inspectFollow(pending, mark, loadConfig(configPath)),
        async append(fields, ifLatest) {
          if (config.ledger.startsWith("dispatch://")) await requireDispatchSession(session);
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
    const records = await ledger.readDays();
    const entry = records.find(
      (row) => row.id === id && (row.type === "next_due" || row.type === "follow_claim")
    );
    if (entry) {
      await requireDispatchSession(session);
      await report(config, {
        type: "follow_failed",
        kind: entry.kind,
        item: entry.item,
        session,
        at: new Date().toISOString(),
        key: `follow_failed:${id}`,
        message: error instanceof Error ? error.message : String(error),
      });
    }
    throw error;
  }
}

export function registerFollowCommand() {
  registerFollowEntries();
  registerDispatchDecisionObserver(observeDispatchDecision);
  registerOverdueWork(prepareFollowWork);
  registerCommand("follow", followCommand);
}
