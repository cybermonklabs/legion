import { existsSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { configuredShadowDispatchFallback } from "../kinds/dispatch/shadow-compat.ts";
import { dispatchKindSources, dispatchReplaySource } from "../kinds/dispatch/source.ts";
import {
  type GitHubReviewDelivery,
  registeredKind,
  registeredSources,
  registerSource,
} from "../kinds/registry.ts";
import { ConfigError, loadConfig, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { deliverFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { judgeDirectory } from "./judge-runtime.ts";
import { pruneJudgeTranscripts } from "./judge-transcripts.ts";
import { openLedger } from "./ledger.ts";
import { readGrantProjectRepositories, stopForConfigError } from "./lifecycle.ts";
import {
  requireCurrentLedger,
  requireReportDestination,
  withLedgerLocationLock,
} from "./lifecycle-location.ts";
import { wakeDayReports } from "./wake-day-reports.ts";
import {
  checkWakeDeadline,
  WakeDeadlineExceeded,
  wakeDeadlineSignal,
  withWakeDeadline,
} from "./wake-deadline.ts";
import { expiredWake, runWake, scopeSource, type WakeRuntime } from "./wake-engine.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { refreshWriteGrants } from "./wake-grants.ts";
import { graphClaims } from "./wake-graph-claims.ts";
import { registeredOverdueWork, wakeHooks } from "./wake-hooks.ts";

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
  if (!existsSync(lock)) return false;
  checkWakeDeadline();
  return (
    Bun.spawnSync(["flock", "-n", "-E", "42", lock, "true"], { stdout: "ignore", stderr: "ignore" })
      .exitCode === 42
  );
}

export async function wakeCommand(args: string[], configPath?: string) {
  const now = new Date();
  try {
    return await withWakeDeadline({}, () =>
      withLedgerLocationLock(configPath, false, () => runWakeCommand(args, configPath, now))
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) return expiredWake();
    throw error;
  }
}

async function runWakeCommand(args: string[], configPath: string | undefined, now: Date) {
  const { values } = parseArgs({ args, options: { "github-event-json": { type: "string" } } });
  const input = values["github-event-json"];
  if (input !== undefined && input !== "-")
    throw new Error("Use --github-event-json - to read a GitHub delivery");
  const githubDelivery = input ? readDelivery(JSON.parse(await Bun.stdin.text())) : undefined;
  checkWakeDeadline();
  let config: ProxyConfig;
  try {
    config = loadConfig(configPath);
  } catch (error) {
    checkWakeDeadline();
    if (!(error instanceof ConfigError)) throw error;
    await stopForConfigError(configPath, error);
    return { stopped: true, error: error.message };
  }
  await requireReportDestination(config);
  checkWakeDeadline();
  const ledgerRef = requireCurrentLedger(config);
  const ledger = openLedger(ledgerRef);
  let records = await ledger.readDays();
  checkWakeDeadline();
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID;
  const active = session ? { config, ledger, now, session } : undefined;
  const claimedGraphAsks = graphClaims(config, registeredKind("graph_items")?.source);
  let writes: Promise<unknown> = Promise.resolve();
  const dayReports = wakeDayReports(config, ledgerRef, ledger);
  const append: WakeRuntime["append"] = (fields) => {
    checkWakeDeadline();
    if (!session) throw new Error("The owner proxy has no parent session ID");
    const entry = newEntry({
      ...JSON.parse(JSON.stringify(fields)),
      session,
      actor: fields.actor ?? `agent:${session}`,
    });
    const write = writes.then(() => dayReports.append(entry));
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
  let sources = scopedSources();
  const lifecycle = records.findLast(({ type }) => type === "start" || type === "stop");
  if (active && lifecycle?.type === "start" && sources.length > 0 && !githubDelivery) {
    await dayReports.recover();
  }
  if (!githubDelivery) await pruneJudgeTranscripts(now.getTime(), wakeDeadlineSignal());
  if (active && !githubDelivery && lifecycle?.type === "start") {
    for (const hook of wakeHooks) {
      checkWakeDeadline();
      await hook.onPeriodicWake?.(active);
    }
  }
  if (
    active &&
    !githubDelivery &&
    sources.length > 0 &&
    lifecycle?.type === "start" &&
    wakeHooks.some(({ beforeModes }) => beforeModes)
  ) {
    for (const hook of wakeHooks) {
      checkWakeDeadline();
      await hook.beforeModes?.(active);
    }
    checkWakeDeadline();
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
            for (const hook of wakeHooks) {
              checkWakeDeadline();
              await hook.beforeWork?.(active);
            }
            checkWakeDeadline();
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
  if (active && result.wake && !githubDelivery && !result.stopped) {
    checkWakeDeadline();
    const latest = wakeHooks.some(({ scheduledWork }) => scheduledWork)
      ? await ledger.readDays()
      : [];
    for (const hook of wakeHooks) {
      checkWakeDeadline();
      result.work.push(...(hook.scheduledWork?.({ config, records: latest, now }) ?? []));
      checkWakeDeadline();
      result.work.push(...((await hook.learningWork?.(config, ledger, now)) ?? []));
    }
  }
  return result;
}
