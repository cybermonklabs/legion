import { parseArgs } from "node:util";
import { captureCommand } from "./commands.ts";
import { ConfigError, effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { modeForGrantRequests } from "./config-mode.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import {
  ownerProxyRole,
  proxySession,
  type ReportConfig,
  reportUsingLedger,
} from "./failure-report.ts";
import { asObject, field } from "./json.ts";
import { type Ledger, LedgerConflictError, openLedger } from "./ledger.ts";
import { requestGrants } from "./lifecycle-grants.ts";
import { runStartHooks, runStopHooks } from "./lifecycle-hooks.ts";
import { readLedgerLocation, writeLedgerLocation } from "./lifecycle-location.ts";
import { type LifecycleFields, lifecycleState, stopLifecycle } from "./lifecycle-state.ts";
import { statusOf } from "./lifecycle-status.ts";
import { pendingReports } from "./wake-reports.ts";

export { registerStartHook, registerStopHook } from "./lifecycle-hooks.ts";
export { lifecycleState, stopAction, stopWork } from "./lifecycle-state.ts";

const TIMEOUT_MS = 30_000;

function stopLedger(ledger: Ledger) {
  return {
    read: () => ledger.readDays(),
    async append(fields: LifecycleFields, ifLatest?: string): Promise<ProxyEntry | null> {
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

export async function readProjectRepositories(): Promise<Record<string, string>> {
  const result = await captureCommand(["dispatch", "api", "--path", "/api/v1/projects"], {
    timeoutMs: TIMEOUT_MS,
  });
  if (result.code !== 0)
    throw new Error(`Could not read project repositories: ${result.stderr.trim()}`);
  const rows: unknown = JSON.parse(result.stdout);
  if (!Array.isArray(rows))
    throw new Error("Dispatch answered without a list of project repositories");
  return Object.fromEntries(
    rows.flatMap((row: unknown) => {
      const key = field(row, "key");
      const repo = field(row, "default_repo");
      return typeof key === "string" && typeof repo === "string" ? [[key, repo]] : [];
    })
  );
}

export async function readGrantProjectRepositories(config: ProxyConfig) {
  const needsProjectRepositories =
    config.credentials.github &&
    Object.values(config.projects).some(
      ({ kinds }) => kinds?.code_owner_reviews !== undefined || kinds?.deployments !== undefined
    );
  return needsProjectRepositories ? await readProjectRepositories() : {};
}

export async function runStart(args: string[], configPath?: string) {
  parseArgs({ args });
  const config = loadConfig(configPath);
  const ledger = openLedger(config.ledger);
  const records = await ledger.readDays();
  const current = lifecycleState(records);
  const session = proxySession();
  const role = ownerProxyRole(config);
  if (
    current.active &&
    current.start?.session === session &&
    current.start.config_at === config.changed_at
  ) {
    writeLedgerLocation(config.path, config.ledger);
    await runStartHooks(config);
    return { started: current.start.id, role, grants: current.start.grants };
  }
  const repos = await readGrantProjectRepositories(config);
  const grants = await requestGrants(
    config,
    (kind, project) => modeForGrantRequests(config, records, kind, project),
    (command) => captureCommand(command, { timeoutMs: TIMEOUT_MS }),
    repos
  );
  const { owner, report_to, report_project } = config;
  const start = await ledger.append(
    newEntry({
      type: "start",
      kind: "proxy",
      state: "running",
      session,
      actor: session,
      role,
      grants,
      config_at: config.changed_at,
      report_route: {
        owner,
        ...(report_to && { report_to }),
        ...(report_project && { report_project }),
      },
    })
  );
  writeLedgerLocation(config.path, config.ledger);
  await runStartHooks(config);
  return { started: start.id, role, grants };
}

function savedReportRoute(ref: string, start: ProxyEntry | undefined): ReportConfig {
  const route = asObject(start?.report_route);
  const email = field(route?.owner, "email");
  const github = field(route?.owner, "github");
  if (typeof email !== "string" || typeof github !== "string")
    throw new Error("The prior start has no report route");
  return {
    ledger: ref,
    owner: { email, github },
    report_to: typeof route?.report_to === "string" ? route.report_to : undefined,
    report_project: typeof route?.report_project === "string" ? route.report_project : undefined,
  };
}

export async function stopForConfigError(configPath: string | undefined, error: unknown) {
  const reason = error instanceof Error ? error.message : String(error);
  const ref = readLedgerLocation(configPath);
  if (!ref) throw new Error(`${reason}\nNo prior owner proxy start recorded a ledger location`);
  const ledger = openLedger(ref);
  const records = await ledger.readDays();
  const state = lifecycleState(records);
  if (state.stop && !state.active) {
    const key = `config_error:${state.stop.id}`;
    const retry = [...pendingReports(records)].find(({ failure }) => failure.key === key);
    if (retry) {
      await reportUsingLedger(
        savedReportRoute(ref, state.start),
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
    savedReportRoute(ref, state.start),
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
  const ledger = openLedger(config.ledger);
  const pending = await stopLifecycle(stopLedger(ledger), values.reason ?? "Owner requested stop");
  await runStopHooks(config);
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
  const records = await openLedger(config.ledger).readDays();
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
