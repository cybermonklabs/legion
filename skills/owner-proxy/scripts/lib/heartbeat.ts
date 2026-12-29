import { hostname } from "node:os";
import { parseArgs } from "node:util";
import { registerCommand } from "./cli.ts";
import { captureCommand } from "./commands.ts";
import { loadConfig, type ProxyConfig } from "./config.ts";
import { proxySession, report } from "./failure-report.ts";
import { registerStartHook, registerStopHook } from "./lifecycle-hooks.ts";
import { registerWakeHooks } from "./wake-hooks.ts";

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

async function runMonitoring(config: ProxyConfig, action: MonitoringAction, stdin?: string) {
  try {
    let grant = "DATADOG_HOST_INTAKE=DD_API_KEY";
    if (action !== "heartbeat") {
      const name = process.env.OWNER_PROXY_DATADOG_DOWNTIME_SECRET;
      if (!name || !/^[A-Z][A-Z0-9_]*$/.test(name)) {
        throw new Error(
          "Set OWNER_PROXY_DATADOG_DOWNTIME_SECRET to the broker name of the Datadog downtime token"
        );
      }
      grant = `${name}=DD_DOWNTIME_TOKEN`;
    }
    const result = await captureCommand(
      [
        "agent-secrets",
        grant,
        "--wait",
        "0s",
        "--reason",
        `Owner proxy: send Datadog ${action}`,
        "--",
        process.execPath,
        `${import.meta.dir}/datadog-monitoring.ts`,
        action,
        config.owner.github.toLowerCase(),
      ],
      { timeoutMs: 30_000, stdin }
    );
    if (result.code !== 0) {
      throw new Error(
        result.timedOut ? "Datadog call timed out" : `Datadog call exited ${result.code}`
      );
    }
  } catch (error) {
    const message = error instanceof Error ? error.message : "Datadog call failed";
    const failure = `${action} for owner-proxy-${config.owner.github}: ${message}`;
    try {
      await report(config, {
        type: action === "heartbeat" ? "heartbeat_failed" : "downtime_failed",
        message: failure,
        at: new Date().toISOString(),
      });
    } catch (reportError) {
      throw new AggregateError(
        [error, reportError],
        `${failure}. Failure report did not complete: ${String(reportError)}`
      );
    }
    throw new Error(failure);
  }
}

async function sendHeartbeat(config: ProxyConfig, session: string, now: number) {
  const identity = {
    owner: config.owner.github.toLowerCase(),
    pod: process.env.AGENT_SESSION_POD_NAME || process.env.POD_NAME || hostname(),
    session,
    node: process.env.AGENT_SESSION_NODE_NAME,
  };
  await runMonitoring(config, "heartbeat", JSON.stringify(heartbeatSeries(identity, now)));
  return { heartbeat: new Date(now).toISOString(), ...identity };
}

export function registerHeartbeatCommands(): void {
  registerCommand("heartbeat", async (args, configPath) => {
    parseArgs({ args });
    return sendHeartbeat(loadConfig(configPath), proxySession(), Date.now());
  });
  registerWakeHooks({
    async onPeriodicWake({ config, now, session }) {
      try {
        await sendHeartbeat(config, session, now.getTime());
      } catch (error) {
        console.error(String(error));
      }
    },
  });
  registerStartHook(async (config) => {
    await sendHeartbeat(config, proxySession(), Date.now());
    await runMonitoring(config, "start");
  });
  registerStopHook((config) => runMonitoring(config, "stop"));
}
