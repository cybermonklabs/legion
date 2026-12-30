import { createHash, randomUUID } from "node:crypto";
import { parseArgs } from "node:util";
import { readDispatchEventHead } from "../kinds/dispatch/source.ts";
import { captureCommand } from "./commands.ts";
import {
  ConfigError,
  effectiveMode,
  KINDS,
  type Kind,
  loadConfig,
  type ProxyConfig,
} from "./config.ts";
import { modeForGrantRequests } from "./config-mode.ts";
import {
  proveDowntime,
  provenLegacyStop,
  publishDowntime,
  routeHeartbeat,
} from "./downtime-request.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import {
  ownerProxyRole,
  proxySession,
  type ReportConfig,
  reportUsingLedger,
} from "./failure-report.ts";
import { runMonitoring, sendHeartbeat } from "./heartbeat.ts";
import { type Ledger, LedgerConflictError, latestStopRequest, openLedger } from "./ledger.ts";
import { requestGrants } from "./lifecycle-grants.ts";
import {
  readLedgerLocation,
  requireCurrentLedger,
  requireReportDestination,
  savedReportRoute,
  writeLedgerLocation,
} from "./lifecycle-location.ts";
import { readGrantProjectRepositories } from "./lifecycle-projects.ts";
import {
  type LifecycleFields,
  lifecycleState,
  stopLifecycle,
  stopWork,
} from "./lifecycle-state.ts";
import { statusOf } from "./lifecycle-status.ts";
import { pendingReports } from "./wake-reports.ts";

export { readGrantProjectRepositories, readProjectRepositories } from "./lifecycle-projects.ts";
export { lifecycleState, stopAction, stopWork } from "./lifecycle-state.ts";

const TIMEOUT_MS = 30_000;

function stopLedger(ledger: Ledger) {
  return {
    read: () => ledger.readDays(),
    async append(fields: LifecycleFields, ifLatest?: string) {
      const session = proxySession();
      try {
        return await ledger.append(newEntry({ ...fields, session, actor: session }), { ifLatest });
      } catch (error) {
        if (ifLatest && error instanceof LedgerConflictError) return null;
        throw error;
      }
    },
  };
}

function downtimePublished(records: readonly ProxyEntry[], nonce: string) {
  return records.some(
    (entry) =>
      entry.kind === "proxy" && entry.type === "report" && entry.downtime_published === nonce
  );
}

async function publishAndRecord(
  config: ReportConfig,
  ledger: Ledger,
  nonce: string,
  stopId?: string
) {
  await publishDowntime(config.owner.github.toLowerCase(), nonce);
  const session = proxySession();
  await ledger.append(
    newEntry({
      type: "report",
      kind: "proxy",
      downtime_published: nonce,
      downtime_legacy_stop_id: stopId,
      session,
      actor: session,
    })
  );
}

async function pulseRunningProxy(
  config: ProxyConfig,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  start: ProxyEntry,
  session: string,
  now: number
) {
  const sessions = new Set([session, start.session]);
  let nonce = typeof start.downtime_nonce === "string" ? start.downtime_nonce : undefined;
  const ready = nonce !== undefined && downtimePublished(records, nonce);
  const history = { ledger, records };
  const marker = await runMonitoring(config, history, "route", () =>
    routeHeartbeat(config, sessions)
  ).catch((error: unknown) => {
    if (nonce && !ready) throw error;
    console.error(String(error));
    return undefined;
  });
  await sendHeartbeat(config, history, session, now);
  if (!nonce && marker?.action === "start") nonce = marker.nonce;
  if (!nonce && marker?.action === "stop") {
    const hex = createHash("sha256").update(start.id).digest("hex");
    nonce = hex.slice(0, 32).replace(/(.{8})(.{4})(.{4})(.{4})(.{12})/, "$1-$2-$3-$4-$5");
  }
  if (!nonce) return;
  const request = nonce;
  await runMonitoring(config, history, "start", async () => {
    if (ready || downtimePublished(records, request)) {
      await publishDowntime(config.owner.github.toLowerCase(), request);
    } else {
      await proveDowntime(config, "start", request, sessions, marker);
      await publishAndRecord(config, ledger, request);
    }
  });
}

async function finishOwnerStop(
  config: ReportConfig,
  ledger: Ledger,
  records: readonly ProxyEntry[],
  request: { entry: ProxyEntry; nonce: string; reason: string }
) {
  if (downtimePublished(records, request.nonce)) return stopWork(records);
  return runMonitoring(config, { ledger, records }, "stop", async () => {
    const sessions = new Set([proxySession(), request.entry.session]);
    await proveDowntime(config, "stop", request.nonce, sessions);
    const pending = await stopLifecycle(stopLedger(ledger), request.reason);
    await publishAndRecord(config, ledger, request.nonce);
    return pending;
  });
}

export async function reconcileWakeLifecycle(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[],
  session: string,
  now: Date,
  periodic: boolean
) {
  const { active, start, stop } = lifecycleState(records);
  const request = latestStopRequest(records);
  if (request) {
    if (!periodic || downtimePublished(records, request.nonce)) return records;
    try {
      await finishOwnerStop(
        savedReportRoute(config.ledger, request.entry),
        ledger,
        records,
        request
      );
    } catch (error) {
      console.error(String(error));
      records = await ledger.readDays();
      if (lifecycleState(records).active) {
        try {
          await sendHeartbeat(config, { ledger, records }, session, now.getTime(), true);
        } catch (intakeError) {
          console.error(String(intakeError));
        }
      }
      return records;
    }
    return ledger.readDays();
  }
  try {
    if (periodic && active && start) {
      await pulseRunningProxy(config, ledger, records, start, session, now.getTime());
    } else if (
      periodic &&
      !active &&
      stop &&
      typeof start?.downtime_nonce !== "string" &&
      !records.some((entry) => entry.downtime_legacy_stop_id === stop.id)
    ) {
      await runMonitoring(config, { ledger, records }, "stop", async () => {
        const nonce = await provenLegacyStop(config, stop, session);
        if (nonce) await publishAndRecord(config, ledger, nonce, stop.id);
      });
    }
  } catch (error) {
    console.error(String(error));
  }
  return records;
}

export async function runStart(args: string[], configPath?: string) {
  parseArgs({ args });
  const config = loadConfig(configPath);
  await requireReportDestination(config);
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const { active, start: prior } = lifecycleState(records);
  const session = proxySession();
  const role = ownerProxyRole(config);
  let start = prior;
  writeLedgerLocation(config.path, config.ledger);
  if (
    !active ||
    latestStopRequest(records) ||
    start?.session !== session ||
    start.config_at !== config.changed_at
  ) {
    const mode = (kind: Kind, project?: string) =>
      modeForGrantRequests(config, records, kind, project);
    const grants = await requestGrants(
      config,
      mode,
      (command) => captureCommand(command, { timeoutMs: TIMEOUT_MS }),
      await readGrantProjectRepositories(config),
      records
    );
    const live = [undefined, ...Object.keys(config.projects)].some(
      (project) => mode("approvals", project) !== "off" || mode("questions", project) !== "off"
    );
    const hasDispatchHistory = records.some(
      ({ kind, type, dispatch_events_off }) =>
        kind === "proxy" &&
        (type === "cursor" || (type === "start" && dispatch_events_off !== true))
    );
    const boundary = !live
      ? { dispatch_events_off: true }
      : hasDispatchHistory
        ? {}
        : { event_cursor: await readDispatchEventHead(config) };
    const { owner, report_to, report_project } = config;
    start = await ledger.append(
      newEntry({
        type: "start",
        kind: "proxy",
        state: "running",
        session,
        actor: session,
        role,
        grants,
        ...boundary,
        config_at: config.changed_at,
        downtime_nonce: randomUUID(),
        graph_records: config.graph.recordsProject
          ? `dispatch://${config.graph.recordsProject}`
          : undefined,
        report_route: {
          owner,
          ...(report_to && { report_to }),
          ...(report_project && { report_project }),
        },
      })
    );
  }
  await pulseRunningProxy(config, ledger, records, start, session, Date.now());
  return { started: start.id, role, grants: start.grants };
}

export async function stopForConfigError(configPath: string | undefined, error: unknown) {
  const reason = error instanceof Error ? error.message : String(error);
  const ref = readLedgerLocation(configPath);
  if (!ref) throw new Error(`${reason}\nNo prior owner proxy start recorded a ledger location`);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  const state = lifecycleState(records);
  const request = latestStopRequest(records);
  if (request && !downtimePublished(records, request.nonce)) {
    const pending = await finishOwnerStop(
      savedReportRoute(ref, request.entry),
      ledger,
      records,
      request
    );
    return { stopped: true, reason: request.reason, pending };
  }
  const route =
    records.findLast(
      (record) => record.type === "ledger_switch" && record.start_id === state.start?.id
    ) ?? state.start;
  if (state.stop && !state.active) {
    const key = `config_error:${state.stop.id}`;
    const retry = [...pendingReports(records)].find(({ failure }) => failure.key === key);
    if (retry) {
      await reportUsingLedger(
        savedReportRoute(ref, route),
        retry.failure,
        state.start?.session,
        ledger,
        retry.previous,
        retry.retryOf
      );
    }
    return { stopped: true, reason: state.stop.reason };
  }
  const pending = await stopLifecycle(stopLedger(ledger), reason);
  const stop = lifecycleState(await ledger.readDays()).stop;
  if (!stop) throw new Error("The config failure stop could not be read back");
  await reportUsingLedger(
    savedReportRoute(ref, route),
    {
      type: "config_error",
      message: reason,
      at: stop.at,
      key: `config_error:${stop.id}`,
    },
    state.start?.session,
    ledger
  );
  return { stopped: true, reason, pending };
}

export async function runStop(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: { reason: { type: "string" } } });
  let config: ProxyConfig;
  try {
    config = loadConfig(configPath);
  } catch (error) {
    if (error instanceof ConfigError) return stopForConfigError(configPath, error);
    throw error;
  }
  const ref = readLedgerLocation(config.path) ?? config.ledger;
  const ledger = openLedger(ref);
  writeLedgerLocation(config.path, ref);
  const records = await ledger.readDays();
  let request = latestStopRequest(records);
  if (!request) {
    const session = proxySession();
    const nonce = randomUUID();
    const reason = values.reason ?? "Owner requested stop";
    const { owner, report_to, report_project } = config;
    const entry = await ledger.append(
      newEntry({
        type: "report",
        kind: "proxy",
        stop_nonce: nonce,
        stop_reason: reason,
        report_route: {
          owner,
          ...(report_to && { report_to }),
          ...(report_project && { report_project }),
        },
        session,
        actor: session,
      })
    );
    request = { entry, nonce, reason };
  }
  const pending = await finishOwnerStop(
    savedReportRoute(ref, request.entry),
    ledger,
    records,
    request
  );
  return { stopped: true, draining: pending.length > 0, pending };
}

export async function runStatus(args: string[], configPath?: string) {
  parseArgs({ args });
  let config: ProxyConfig;
  try {
    config = loadConfig(configPath);
  } catch (error) {
    if (!(error instanceof ConfigError)) throw error;
    const ref = readLedgerLocation(configPath);
    if (!ref) throw error;
    return { ...(await statusOf(await openLedger(ref).readDays())), config_error: error.message };
  }
  const records = await openLedger(readLedgerLocation(config.path) ?? config.ledger).readDays();
  const modes = Object.fromEntries(
    KINDS.map((kind) => [kind, effectiveMode(config, records, kind)])
  );
  const projects = Object.fromEntries(
    Object.keys(config.projects).map((project) => [
      project,
      Object.fromEntries(
        KINDS.map((kind) => [kind, effectiveMode(config, records, kind, project)])
      ),
    ])
  );
  return { ...(await statusOf(records)), role: ownerProxyRole(config), modes, projects };
}
