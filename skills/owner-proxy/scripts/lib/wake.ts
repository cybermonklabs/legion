import {
  dispatchKindSources,
  EVENT_PAGE_SIZE,
  readDispatchEventHead,
  readDispatchEventIndex,
} from "../kinds/dispatch/source.ts";
import { registeredKind, registeredSources, registerSource, type Source, type SourceScope } from "../kinds/registry.ts";
import { ConfigError, effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { report } from "./failure-report.ts";
import { openLedger } from "./ledger.ts";
import { stopForConfigError } from "./lifecycle.ts";
import { runWake, type WakeRuntime, type WakeScope } from "./wake-engine.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";

function scopeSource(source: Source, config: ProxyConfig, records: readonly ProxyEntry[]): WakeScope | undefined {
  const kind = KINDS.find((candidate) => candidate === source.kind);
  const registration = registeredKind(source.kind);
  const mode: WakeScope["mode"] = kind
    ? (project) => effectiveMode(config, records, kind, project)
    : () => source.kind === "graph_items" ? config.graph.mode : "off";
  const projects = Object.keys(config.projects);
  const ownerMode = mode();
  const liveProjects = projects.filter((project) => mode(project) !== "off");
  if (ownerMode === "off" && liveProjects.length === 0) return undefined;
  const scope: SourceScope = ownerMode === "off"
    ? { config, projects: liveProjects }
    : { config, excludeProjects: projects.filter((project) => mode(project) === "off") };
  const fromEvent = source.fromEvents;
  const due = registration?.verdictDueMs;
  return {
    kind: source.kind,
    mode,
    cap: registration?.cap,
    verdictDueMs: typeof due === "function" ? due(config) : due,
    waiting: () => source.readWaiting(scope),
    full: () => source.readFull(scope),
    fromEvent: fromEvent ? (event) => fromEvent(event, scope) : undefined,
  };
}

for (const source of dispatchKindSources) registerSource(source);

export async function wakeCommand(args: string[], configPath?: string) {
  if (args.length > 0) throw new Error("Usage: owner-proxy wake [--config <path>]");
  let config: ProxyConfig;
  try {
    config = loadConfig(configPath);
  } catch (error) {
    if (!(error instanceof ConfigError)) throw error;
    await stopForConfigError(configPath, error);
    return { stopped: true, error: error.message };
  }
  const ledger = openLedger(config.ledger);
  const records = await ledger.readDays();
  const sources = registeredSources().flatMap((source) => {
    const scope = scopeSource(source, config, records);
    return scope ? [scope] : [];
  });
  const dispatchActive = sources.some(({ kind }) => DISPATCH_KINDS.some((name) => name === kind));
  const session = process.env.OMP_SESSION_ID ?? process.env.ENVOY_SESSION_ID ?? process.env.CLAUDE_CODE_SESSION_ID;
  const runtime: WakeRuntime = {
    now: new Date(),
    records,
    sources,
    alwaysAsk: config.always_ask,
    append(fields) {
      if (!session) throw new Error("The owner proxy has no parent session ID");
      const persisted = JSON.parse(JSON.stringify(fields));
      return ledger.append(newEntry({ ...persisted, session, actor: `agent:${session}` }));
    },
    report: (failure) => report(config, { ...failure, session }),
    dispatch: dispatchActive ? {
      pageSize: EVENT_PAGE_SIZE,
      head: () => readDispatchEventHead(config),
      events: (cursor) => readDispatchEventIndex(config, cursor),
    } : undefined,
  };
  return await runWake(runtime);
}
