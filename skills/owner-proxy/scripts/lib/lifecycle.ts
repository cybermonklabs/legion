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
import { newEntry } from "./entry.ts";
import { ownerProxyRole, proxySession, reportUsingLedger } from "./failure-report.ts";
import { type Ledger, LedgerConflictError, openLedger } from "./ledger.ts";
import { requestGrants } from "./lifecycle-grants.ts";
import { runStartHooks, runStopHooks } from "./lifecycle-hooks.ts";
import {
  readLedgerLocation,
  requireCurrentLedger,
  requireReportDestination,
  savedReportRoute,
  withLedgerLocationLock,
  writeLedgerLocation,
} from "./lifecycle-location.ts";
import { readGrantProjectRepositories } from "./lifecycle-projects.ts";
import { type LifecycleFields, lifecycleState, stopLifecycle } from "./lifecycle-state.ts";
import { statusOf } from "./lifecycle-status.ts";
import { pendingReports } from "./wake-reports.ts";

export { registerStartHook, registerStopHook } from "./lifecycle-hooks.ts";
export { readGrantProjectRepositories, readProjectRepositories } from "./lifecycle-projects.ts";
export { lifecycleState, stopAction, stopWork } from "./lifecycle-state.ts";

const TIMEOUT_MS = 30_000;

function stopLedger(ledger: Ledger, ownerRequested = false) {
  return {
    read: () => ledger.readDays(),
    async append(fields: LifecycleFields, ifLatest?: string) {
      const session = proxySession();
      try {
        const entry = newEntry({
          ...fields,
          ...(ownerRequested && fields.type === "stop" && { owner_requested: true }),
          session,
          actor: session,
        });
        return await ledger.append(entry, { ifLatest });
      } catch (error) {
        if (ifLatest && error instanceof LedgerConflictError) return null;
        throw error;
      }
    },
  };
}

export async function runStart(args: string[], configPath?: string) {
  parseArgs({ args });
  const config = loadConfig(configPath);
  return withLedgerLocationLock(config.path, false, () => startWithConfig(config));
}

async function startWithConfig(config: ProxyConfig) {
  await requireReportDestination(config);
  const ledger = openLedger(requireCurrentLedger(config));
  const records = await ledger.readDays();
  const { active, start: prior } = lifecycleState(records);
  const session = proxySession();
  const role = ownerProxyRole(config);
  let start = prior;
  if (!active || start?.session !== session || start.config_at !== config.changed_at) {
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
    const { owner, report_to } = config;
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
        graph_records: config.graph.recordsProject
          ? `dispatch://${config.graph.recordsProject}`
          : undefined,
        report_route: { owner, report_to },
      })
    );
  }
  writeLedgerLocation(config.path, config.ledger);
  await runStartHooks(config);
  return { started: start.id, role, grants: start.grants };
}

export async function stopForConfigError(configPath: string | undefined, error: unknown) {
  const reason = error instanceof Error ? error.message : String(error);
  const ref = readLedgerLocation(configPath);
  if (!ref) throw new Error(`${reason}\nNo prior owner proxy start recorded a ledger location`);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  const state = lifecycleState(records);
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
  const pending = await stopLifecycle(
    stopLedger(ledger, true),
    values.reason ?? "Owner requested stop"
  );
  await runStopHooks({ ...config, ledger: ref });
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
