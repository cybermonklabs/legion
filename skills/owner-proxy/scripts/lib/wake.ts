import { existsSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import {
  configuredShadowDispatchFallback,
  type ShadowDispatchFallback,
} from "../kinds/dispatch/shadow-compat.ts";
import { dispatchKindSources, dispatchReplaySource } from "../kinds/dispatch/source.ts";
import {
  type GitHubReviewDelivery,
  registeredKind,
  registeredSources,
  registerSource,
  type Source,
  sourceScopeForMode,
} from "../kinds/registry.ts";
import { ConfigError, effectiveMode, KINDS, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { deliverFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { judgeDirectory } from "./judge-runtime.ts";
import { latestStopRequest, openLedger } from "./ledger.ts";
import {
  readGrantProjectRepositories,
  reconcileWakeLifecycle,
  stopForConfigError,
} from "./lifecycle.ts";
import {
  requireCurrentLedger,
  requireReportDestination,
  withLifecycleLock,
} from "./lifecycle-location.ts";
import { runWake, type WakeRuntime, type WakeScope } from "./wake-engine.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { refreshWriteGrants } from "./wake-grants.ts";
import { graphClaims } from "./wake-graph-claims.ts";
import { registeredOverdueWork, wakeHooks } from "./wake-hooks.ts";

function scopeSource(
  source: Source,
  config: ProxyConfig,
  records: () => readonly ProxyEntry[],
  claimedGraphAsks: () => Promise<ReadonlySet<string>>,
  dispatchFallback: ShadowDispatchFallback | undefined
): WakeScope | undefined {
  const kind = KINDS.find((candidate) => candidate === source.kind);
  const registration = registeredKind(source.kind);
  const mode: WakeScope["mode"] = kind
    ? (project) => effectiveMode(config, records(), kind, project)
    : () => (source.kind === "graph_items" ? config.graph.mode : "off");
  const scope = sourceScopeForMode(config, mode);
  if (source.kind === "approvals" || source.kind === "questions")
    scope.dispatchFallback = dispatchFallback;
  if (source.kind === "questions") scope.claimedGraphAsks = claimedGraphAsks;
  if (scope.projects?.length === 0) return undefined;
  const fromEvent = source.fromEvents;
  const readGitHubEvent = source.readGitHubEvent;
  const due = registration?.verdictDueMs;
  return {
    kind: source.kind,
    mode,
    cap: registration?.cap,
    verdictDueMs: typeof due === "function" ? due(config) : due,
    waiting: () => source.readWaiting(scope),
    full: () => source.readFull(scope),
    fromEvent: fromEvent ? (event) => fromEvent(event, scope) : undefined,
    readGitHubEvent: readGitHubEvent ? (delivery) => readGitHubEvent(scope, delivery) : undefined,
    allowsWork: source.scopeWork?.(scope),
  };
}

for (const source of dispatchKindSources) registerSource(source);

function readDelivery(value: unknown): GitHubReviewDelivery {
  const { repository, number, at, action } = asObject(value) ?? {};
  if (
    typeof repository !== "string" ||
    !/^[\w.-]+\/[\w.-]+$/.test(repository) ||
    typeof number !== "number" ||
    !Number.isSafeInteger(number) ||
    number < 1 ||
    typeof at !== "string" ||
    !Number.isFinite(Date.parse(at)) ||
    typeof action !== "string" ||
    !action
  ) {
    throw new Error("The GitHub delivery must name a repository, pull request, time and action");
  }
  return { repository, number, at, action };
}

function judgeRunning(session: string): boolean {
  if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(session)) return false;
  const lock = join(judgeDirectory(session), "process.lock");
  return (
    existsSync(lock) &&
    Bun.spawnSync(["flock", "-n", "-E", "42", lock, "true"], { stdout: "ignore", stderr: "ignore" })
      .exitCode === 42
  );
}

export async function wakeCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({ args, options: { "github-event-json": { type: "string" } } });
  const input = values["github-event-json"];
  if (input !== undefined && input !== "-")
    throw new Error("Use --github-event-json - to read a GitHub delivery");
  const githubDelivery = input ? readDelivery(JSON.parse(await Bun.stdin.text())) : undefined;
  const observation = await withLifecycleLock(configPath, async () => {
    let config: ProxyConfig;
    try {
      config = loadConfig(configPath);
    } catch (error) {
      if (!(error instanceof ConfigError)) throw error;
      await stopForConfigError(configPath, error);
      return { configError: error.message };
    }
    const ledger = openLedger(requireCurrentLedger(config));
    let records = await ledger.readDays();
    if (!latestStopRequest(records)) await requireReportDestination(config);
    const now = new Date();
    const session =
      process.env.OMP_SESSION_ID ??
      process.env.ENVOY_SESSION_ID ??
      process.env.CLAUDE_CODE_SESSION_ID;
    if (session) {
      records = await reconcileWakeLifecycle(
        config,
        ledger,
        records,
        session,
        now,
        !githubDelivery
      );
    }
    return { config, ledger, records, now, session };
  });
  if ("configError" in observation) return { stopped: true, error: observation.configError };
  const { config, ledger, now, session } = observation;
  let { records } = observation;
  const active = session ? { config, ledger, now, session } : undefined;
  const claimedGraphAsks = graphClaims(config, registeredKind("graph_items")?.source);
  let writes: Promise<unknown> = Promise.resolve();
  const append: WakeRuntime["append"] = (fields) => {
    if (!session) throw new Error("The owner proxy has no parent session ID");
    const entry = newEntry({
      ...JSON.parse(JSON.stringify(fields)),
      session,
      actor: fields.actor ?? `agent:${session}`,
    });
    const write = writes.then(() => ledger.append(entry));
    writes = write.catch(() => {});
    return write;
  };
  const dispatchFallback = configuredShadowDispatchFallback(config, () => records, append);
  const scopedSources = () =>
    registeredSources().flatMap((source) => {
      if (githubDelivery && (source.kind !== "code_owner_reviews" || !source.readGitHubEvent))
        return [];
      const scope = scopeSource(source, config, () => records, claimedGraphAsks, dispatchFallback);
      return scope ? [scope] : [];
    });
  const stopRequested = latestStopRequest(records) !== undefined;
  let sources = stopRequested ? [] : scopedSources();
  const lifecycle = records.findLast(({ type }) => type === "start" || type === "stop");
  if (
    active &&
    !githubDelivery &&
    sources.length > 0 &&
    lifecycle?.type === "start" &&
    wakeHooks.some(({ beforeModes }) => beforeModes)
  ) {
    for (const hook of wakeHooks) await hook.beforeModes?.(active);
    records = await ledger.readDays();
    sources = scopedSources();
  }
  const dispatchActive = sources.some(({ kind }) => DISPATCH_KINDS.some((name) => name === kind));
  const runtime: WakeRuntime = {
    now,
    clock: () => new Date(),
    config,
    githubDelivery,
    judgeRunning,
    overdueWork: registeredOverdueWork(config),
    reportActiveGrants: async (state) => {
      const start = records.findLast(({ type }) => type === "start");
      if (start) {
        await refreshWriteGrants(state, config, start, () => readGrantProjectRepositories(config));
        records = state.records as ProxyEntry[];
      }
    },
    beforeWork:
      active && wakeHooks.some(({ beforeWork }) => beforeWork)
        ? async (state) => {
            for (const hook of wakeHooks) await hook.beforeWork?.(active);
            records = await ledger.readDays();
            state.refresh(records);
          }
        : undefined,
    records,
    sources,
    alwaysAsk: config.always_ask,
    append,
    session,
    report: (failure, previous) =>
      deliverFailure(config, failure, undefined, sendFailure, previous),
    dispatch: dispatchActive ? dispatchReplaySource(config, dispatchFallback) : undefined,
  };
  const result = await runWake(runtime);
  if (stopRequested) result.stopped = true;
  if (active && result.wake && !githubDelivery && !result.stopped) {
    const latest = wakeHooks.some(({ scheduledWork }) => scheduledWork)
      ? await ledger.readDays()
      : [];
    for (const hook of wakeHooks) {
      result.work.push(...(hook.scheduledWork?.({ config, records: latest, now }) ?? []));
      result.work.push(...((await hook.learningWork?.(config, ledger, now)) ?? []));
    }
  }
  return result;
}
