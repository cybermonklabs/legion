import { hostname } from "node:os";
import { parseArgs } from "node:util";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { loadConfig } from "./config.ts";
import { proxySession, type ReportConfig, reportUsingLedger } from "./failure-report.ts";
import { openLedger } from "./ledger.ts";

type MonitoringAction = "heartbeat" | "start" | "stop";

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

export async function runMonitoring<T>(
  config: ReportConfig,
  action: MonitoringAction,
  operation: () => Promise<T>,
  localOnly = action === "stop"
): Promise<T> {
  try {
    return await operation();
  } catch (error) {
    const message = error instanceof Error ? error.message : "Datadog call failed";
    const failure = `${action} for owner-proxy-${config.owner.github}: ${message}`;
    const route = localOnly ? { owner: config.owner, ledger: config.ledger } : config;
    try {
      const attempt = await reportUsingLedger(
        route,
        {
          type: action === "heartbeat" ? "heartbeat_failed" : "downtime_failed",
          message: failure,
          at: new Date().toISOString(),
        },
        undefined,
        openLedger(config.ledger)
      );
      if (attempt.errors.length) throw new Error(attempt.errors.join("\n"));
    } catch (reportError) {
      throw new AggregateError(
        [error, reportError],
        `${failure}. Failure report did not complete: ${String(reportError)}`
      );
    }
    throw new Error(failure);
  }
}

export async function sendHeartbeat(
  config: ReportConfig,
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
    return sendHeartbeat(loadConfig(configPath), proxySession(), Date.now());
  });
}
