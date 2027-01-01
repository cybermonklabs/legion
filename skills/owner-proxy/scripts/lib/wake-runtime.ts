import { constants } from "node:fs";
import { open } from "node:fs/promises";
import { join } from "node:path";
import { configuredShadowDispatchFallback } from "../kinds/dispatch/shadow-compat.ts";
import { dispatchReplaySource } from "../kinds/dispatch/source.ts";
import { type GitHubReviewDelivery, registeredKind, registeredSources } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { queueUnrecordedActNotices } from "./failure-act-report.ts";
import { sendFailureWithDestination } from "./failure-delivery.ts";
import { deliverFailure } from "./failure-report.ts";
import { acquireExclusiveFlock } from "./file-flock.ts";
import { judgeDirectory } from "./judge-runtime.ts";
import { pruneJudgeTranscripts } from "./judge-transcripts.ts";
import { openLedger } from "./ledger.ts";
import { readGrantProjectRepositories } from "./lifecycle.ts";
import { requireCurrentLedger, requireReportDestination } from "./lifecycle-location.ts";
import { wakeDayReports } from "./wake-day-reports.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, wakeDeadlineSignal } from "./wake-deadline.ts";
import { runWake, scopeSource, type WakeRuntime } from "./wake-engine.ts";
import { DISPATCH_KINDS } from "./wake-events.ts";
import { refreshWriteGrants } from "./wake-grants.ts";
import { graphClaims } from "./wake-graph-claims.ts";
import { registeredOverdueWork, wakeHooks } from "./wake-hooks.ts";
import { prepareWakeReports } from "./wake-reports.ts";

async function judgeRunning(session: string): Promise<boolean> {
  if (!/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(session)) return false;
  checkWakeDeadline();
  const lock = await open(
    join(judgeDirectory(session), "process.lock"),
    constants.O_RDONLY | constants.O_NONBLOCK
  ).catch((error: NodeJS.ErrnoException) => {
    if (error.code !== "ENOENT") throw error;
  });
  if (!lock) return false;
  try {
    return !(await acquireExclusiveFlock(lock.fd, 0));
  } finally {
    await lock.close();
  }
}

export async function runWakeCommand(
  config: ProxyConfig,
  now: Date,
  githubDelivery?: GitHubReviewDelivery
) {
  try {
    await requireReportDestination(config);
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const ledger = openLedger(requireCurrentLedger(config));
    await queueUnrecordedActNotices(config, await ledger.readDays());
    throw error;
  }
  prepareWakeReports(now.toISOString());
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
      if (githubDelivery && (source.kind !== "code_owner_reviews" || !source.namedRead)) return [];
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
            const askRefs: string[] = [];
            for (const hook of wakeHooks) {
              checkWakeDeadline();
              const refs = await hook.beforeWork?.(active, state);
              if (refs) askRefs.push(...refs);
            }
            checkWakeDeadline();
            records = await ledger.readDays();
            state.refresh(records);
            return askRefs;
          }
        : undefined,
    records,
    sources,
    alwaysAsk: config.always_ask,
    append,
    session,
    report: (failure, previous) =>
      deliverFailure(config, failure, undefined, sendFailureWithDestination, previous),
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
