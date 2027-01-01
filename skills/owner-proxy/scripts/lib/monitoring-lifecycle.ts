import { createHash } from "node:crypto";
import type { ProxyConfig } from "./config.ts";
import { withDispatchCreateLock } from "./dispatch-create-attempt.ts";
import {
  proveDowntime,
  provenLegacyStop,
  publishDowntime,
  routeHeartbeat,
} from "./downtime-request.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession, type ReportConfig } from "./failure-report.ts";
import { registerHeartbeatCommands, runMonitoring, sendHeartbeat } from "./heartbeat.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { registerStartHook, registerStopHook } from "./lifecycle-hooks.ts";
import { requireCurrentLedger } from "./lifecycle-location.ts";
import { lifecycleState } from "./lifecycle-state.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";
import { registerWakeHooks } from "./wake-hooks.ts";

type History = { ledger: Ledger; records: readonly ProxyEntry[] };

function transitionNonce(entry: ProxyEntry) {
  const hex = createHash("sha256").update(`${entry.type}:${entry.id}`).digest("hex");
  return hex.slice(0, 32).replace(/(.{8})(.{4})(.{4})(.{4})(.{12})/, "$1-$2-$3-$4-$5");
}

function publishedNonce(records: readonly ProxyEntry[], nonce: string) {
  const published = records.findLast(
    (entry) =>
      entry.kind === "proxy" && entry.type === "report" && entry.downtime_published === nonce
  );
  if (published) {
    return typeof published.downtime_marker_nonce === "string"
      ? published.downtime_marker_nonce
      : nonce;
  }
}

async function publishAndRecord(
  config: ReportConfig,
  ledger: Ledger,
  nonce: string,
  markerNonce = nonce
) {
  await publishDowntime(config.owner.github.toLowerCase(), markerNonce);
  const session = proxySession();
  await ledger.append(
    newEntry({
      type: "report",
      kind: "proxy",
      session,
      actor: session,
      downtime_published: nonce,
      ...(markerNonce !== nonce && { downtime_marker_nonce: markerNonce }),
    })
  );
}

async function pulse(
  config: ProxyConfig,
  history: History,
  start: ProxyEntry,
  session: string,
  now: number
) {
  const { records, ledger } = history;
  const nonce =
    typeof start.downtime_nonce === "string" ? start.downtime_nonce : transitionNonce(start);
  const sessions = new Set([session, start.session]);
  const ready = publishedNonce(records, nonce);
  const lifecycle = await runMonitoring(config, history, "route", () =>
    routeHeartbeat(config, sessions, history)
  ).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded || !ready) throw error;
    console.error(String(error));
    return undefined;
  });
  await sendHeartbeat(config, history, session, now);
  await runMonitoring(config, history, "start", async () => {
    if (ready) {
      await publishDowntime(config.owner.github.toLowerCase(), ready);
    } else {
      const marker = await proveDowntime(config, "start", nonce, sessions, history, lifecycle);
      await publishAndRecord(config, ledger, nonce, marker);
    }
  });
}

function legacyRequest(records: readonly ProxyEntry[], start: ProxyEntry | undefined) {
  const request = records.findLast(
    (row) =>
      row.kind === "proxy" &&
      row.type === "report" &&
      typeof row.stop_nonce === "string" &&
      (!start || row.id > start.id)
  );
  return typeof request?.stop_nonce === "string"
    ? { nonce: request.stop_nonce, session: request.session }
    : undefined;
}

async function monitorStop(
  config: ProxyConfig,
  history: History,
  session: string,
  now: number,
  explicit: boolean
) {
  const { records, ledger } = history;
  const { active, start, stop } = lifecycleState(records);
  if (active || !stop) return;
  const legacy = legacyRequest(records, start);
  const nonce = legacy?.nonce ?? transitionNonce(stop);
  if (publishedNonce(records, nonce)) return;
  if (!explicit && stop.owner_requested !== true && !legacy) {
    const prior = await provenLegacyStop(config, stop, session);
    if (prior && !publishedNonce(records, prior)) await publishAndRecord(config, ledger, prior);
    return;
  }
  let proved = false;
  try {
    await runMonitoring(config, history, "stop", async () => {
      const marker = await proveDowntime(
        config,
        "stop",
        nonce,
        new Set([session, legacy?.session ?? stop.session]),
        history
      );
      proved = true;
      await publishAndRecord(config, ledger, nonce, marker);
    });
  } catch (error) {
    if (explicit || error instanceof WakeDeadlineExceeded) throw error;
    console.error(String(error));
    if (!proved) await sendHeartbeat(config, history, session, now);
  }
}

interface MonitoringInput {
  config: ProxyConfig;
  ledger: Ledger;
  now: Date;
  session: string;
}

async function runDuringMonitoring<T>(
  input: MonitoringInput,
  phase: (history: History) => Promise<T>
) {
  const { config, ledger } = input;
  return withDispatchCreateLock(
    config.ledger,
    `monitoring:${config.owner.github.toLowerCase()}`,
    async () => {
      return phase({ ledger, records: await ledger.readDays() });
    }
  );
}

async function monitorStart(input: MonitoringInput) {
  await runDuringMonitoring(input, async (history) => {
    const { active, start } = lifecycleState(history.records);
    if (active && start)
      await pulse(input.config, history, start, input.session, input.now.getTime());
  });
}

function monitoringInput(config: ProxyConfig): MonitoringInput {
  return {
    config,
    ledger: openLedger(requireCurrentLedger(config)),
    session: proxySession(),
    now: new Date(),
  };
}

export function registerOwnerProxyMonitoring(): void {
  registerHeartbeatCommands();
  registerStartHook((config) => monitorStart(monitoringInput(config)));
  registerStopHook((config) => {
    const input = monitoringInput(config);
    return runDuringMonitoring(input, (history) =>
      monitorStop(config, history, input.session, input.now.getTime(), true)
    );
  });
  registerWakeHooks({
    async onPeriodicWake(input) {
      try {
        await monitorStart(input);
      } catch (error) {
        if (error instanceof WakeDeadlineExceeded) throw error;
        console.error(String(error));
      }
    },
    async onStoppedPeriodicWake(input) {
      await runDuringMonitoring(input, async (history) => {
        try {
          await monitorStop(input.config, history, input.session, input.now.getTime(), false);
        } catch (error) {
          if (error instanceof WakeDeadlineExceeded) throw error;
          console.error(String(error));
        }
      });
    },
  });
}
