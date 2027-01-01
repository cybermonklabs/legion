import { hostname } from "node:os";
import { parseArgs } from "node:util";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { loadConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { DispatchCreateCommittedUnattributed } from "./failure-delivery.ts";
import { proxySession, type ReportConfig, reportUsingLedger } from "./failure-report.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { stageWakeFailure, wakeReportQueue } from "./report-wake-queue.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";
import { pendingReports } from "./wake-reports.ts";

type MonitoringAction = "heartbeat" | "route" | "start" | "stop";
type MonitoringHistory = {
  ledger: Ledger;
  records: readonly ProxyEntry[];
};

interface HeartbeatIdentity {
  owner: string;
  pod: string;
  session: string;
  node?: string;
}

export function heartbeatSeries(identity: HeartbeatIdentity, now: number) {
  const { owner, pod, session, node } = identity;
  return {
    series: [
      {
        metric: "owner_proxy.heartbeat",
        type: 3,
        points: [{ timestamp: Math.floor(now / 1000), value: 1 }],
        tags: [
          `owner:${owner}`,
          `pod:${pod}`,
          `session:${session}`,
          ...(node ? [`node:${node}`] : []),
        ],
      },
    ],
  };
}

async function recordMonitoringOutcome(
  config: ReportConfig,
  { ledger, records }: MonitoringHistory,
  action: MonitoringAction,
  localOnly: boolean,
  failure?: Error
) {
  const owner = config.owner.github.toLowerCase();
  const condition = `monitoring:${owner}:${action}:${localOnly ? "local" : "owner"}:`;
  const latest = records.findLast(
    (entry) =>
      entry.monitoring_recovered === condition ||
      entry.monitoring_open === condition ||
      (entry.report_retry_of === undefined &&
        typeof entry.attempted_key === "string" &&
        entry.attempted_key.startsWith(condition))
  );
  const active = latest && latest.monitoring_recovered !== condition;
  const route = localOnly ? { owner: config.owner, ledger: config.ledger } : config;
  if (!failure && active) {
    const session = proxySession();
    await ledger.append(
      newEntry({
        kind: "proxy",
        type: "report",
        monitoring_recovered: condition,
        session,
        actor: session,
      })
    );
  }
  const errors: string[] = [];
  for (const pending of wakeReportQueue() ? [] : pendingReports(records)) {
    if (!pending.failure.key?.startsWith(condition)) continue;
    const attempt = await reportUsingLedger(
      route,
      pending.failure,
      undefined,
      ledger,
      pending.previous,
      pending.retryOf
    );
    errors.push(...attempt.errors);
  }
  if (failure && (!active || latest.monitoring_open === condition)) {
    const session = proxySession();
    const at = active ? latest.at : new Date().toISOString();
    if (!active) {
      await ledger.append(
        newEntry({
          kind: "proxy",
          type: "report",
          monitoring_open: condition,
          session,
          actor: session,
          at,
        })
      );
    }
    const notice = {
      type: action === "heartbeat" ? "heartbeat_failed" : "downtime_failed",
      message: failure.message,
      at,
      key: `${condition}${at}`,
    };
    if (await stageWakeFailure(route, notice)) return;
    const attempt = await reportUsingLedger(route, notice, undefined, ledger);
    errors.push(...attempt.errors);
  }
  if (errors.length) throw new Error(errors.join("\n"));
}

export async function runMonitoring<T>(
  config: ReportConfig,
  history: MonitoringHistory,
  action: MonitoringAction,
  operation: () => Promise<T>,
  localOnly = action === "stop"
): Promise<T> {
  let result: T;
  try {
    result = await operation();
  } catch (error) {
    if (
      error instanceof WakeDeadlineExceeded ||
      error instanceof DispatchCreateCommittedUnattributed
    )
      throw error;
    const message = error instanceof Error ? error.message : "Datadog call failed";
    const failure = new Error(`${action} for owner-proxy-${config.owner.github}: ${message}`);
    try {
      await recordMonitoringOutcome(config, history, action, localOnly, failure);
    } catch (reportError) {
      if (reportError instanceof WakeDeadlineExceeded) throw reportError;
      throw new AggregateError(
        [error, reportError],
        `${failure.message}. Failure report did not complete: ${String(reportError)}`
      );
    }
    throw failure;
  }
  await recordMonitoringOutcome(config, history, action, localOnly).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded) throw error;
    console.error(`Could not record monitoring recovery: ${String(error)}`);
  });
  return result;
}

export async function sendHeartbeat(
  config: ReportConfig,
  history: MonitoringHistory,
  session: string,
  now: number,
  localOnly = false
) {
  const identity = {
    owner: config.owner.github.toLowerCase(),
    pod: process.env.AGENT_SESSION_POD_NAME || process.env.POD_NAME || hostname(),
    session,
    node: process.env.AGENT_SESSION_NODE_NAME,
  };
  await runMonitoring(
    config,
    history,
    "heartbeat",
    async () => {
      const result = await captureCommand(
        [
          "agent-secrets",
          "DATADOG_HOST_INTAKE=DD_API_KEY",
          "--wait",
          "0s",
          "--reason",
          "Owner proxy: send Datadog heartbeat",
          "--",
          process.execPath,
          `${import.meta.dir}/datadog-monitoring.ts`,
          "heartbeat",
        ],
        { timeoutMs: 30_000, stdin: JSON.stringify(heartbeatSeries(identity, now)) }
      );
      if (result.code !== 0) {
        throw new Error(
          result.timedOut ? "Datadog call timed out" : `Datadog call exited ${result.code}`
        );
      }
    },
    localOnly
  );
  return { heartbeat: new Date(now).toISOString(), ...identity };
}

export function registerHeartbeatCommands(): void {
  registerCommand("heartbeat", async (args, configPath) => {
    parseArgs({ args });
    const config = loadConfig(configPath);
    const ledger = openLedger(requireCurrentLedger(config));
    const records = await ledger.readDays();
    return sendHeartbeat(config, { ledger, records }, proxySession(), Date.now());
  });
}
