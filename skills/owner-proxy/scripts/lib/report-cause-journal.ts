import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { savedFailurePost } from "./failure-delivery.ts";
import { type PendingReport, reportDeliveryScope } from "./failure-report-journal.ts";
import { completedCauseNotices, readCauseHistory } from "./report-cause-history.ts";
import { reportFilePath } from "./report-destination.ts";
import { hasStartedReportDocument } from "./report-document.ts";
import { type Notice, type Occurrence, planNotice, reportCauseKey } from "./report-notice.ts";
import { hasNamedReport } from "./report-records.ts";
import { reserveWakeReportSlot, wakeReportSlotsRemaining } from "./report-wake-queue.ts";
import { runReportPath, withRunReport } from "./run-report-file.ts";
import type { WakeEntry } from "./wake-state.ts";

interface CausePlan {
  observations: Occurrence[];
  saved: Notice[];
  notices: Notice[];
}

export async function planCauseNotices(
  config: ProxyConfig,
  pending: readonly PendingReport[],
  records: readonly WakeEntry[],
  at: string,
  healthy: ReadonlySet<string>,
  active: ReadonlySet<string>,
  resumeNotice: (notice: Notice) => Promise<void>
): Promise<CausePlan> {
  const scope = reportDeliveryScope(config, "");
  const destination = config.report_to;
  const history = `${runReportPath()}.failure-causes.jsonl`;
  const { open, seen, notices } = await readCauseHistory(history, scope);
  const priorComplete = completedCauseNotices(records);
  // Open notices written before source-scoped keys keep their original cause and receipt.
  const outages = new Map<string, Occurrence>();
  for (const row of open.values()) {
    if (
      (row.failure.type === "source_unreadable" ||
        row.failure.recoveredFrom === "source_unreadable") &&
      row.failure.kind &&
      row.failure.sourceFailure &&
      !outages.has(row.source)
    )
      outages.set(row.source, row);
  }
  const replaced = new Set<string>();
  const started: Notice[] = [];
  const assignedClosures = new Map<string, string>();
  const namedFile = reportFilePath(destination);
  for (const notice of notices.values()) {
    for (const id of notice.closureMembers ?? []) assignedClosures.set(id, notice.key);
    if (priorComplete.has(notice.key)) continue;
    const output = reportFilePath(notice.destination);
    const savedPost = () =>
      savedFailurePost(notice.destination, notice.key, "comments", {
        followSavedDestination: true,
      });
    const comment = await savedPost();
    if (output && (await hasNamedReport(output, notice.key))) {
      started.push(notice);
    } else if (comment) {
      if (namedFile) started.push(notice);
      else await resumeNotice(notice);
    } else if (
      notice.fullList &&
      typeof notice.fullList !== "string" &&
      (await hasStartedReportDocument(notice.destination, notice.fullList))
    ) {
      if (namedFile) {
        started.push(notice);
      } else if (wakeReportSlotsRemaining(config)) {
        await resumeNotice(notice);
        if (await savedPost()) reserveWakeReportSlot(config);
      }
    } else {
      replaced.add(notice.key);
    }
  }
  const limit = wakeReportSlotsRemaining(config);
  const complete = completedCauseNotices(records);
  return withRunReport(
    false,
    async (file) => {
      const recorded = new Set(records.map(({ report_occurrence }) => report_occurrence));
      const observations: Occurrence[] = [];
      const fresh = new Map<string, Occurrence[]>();
      const present = new Set<string>();
      if (!limit) {
        return {
          observations: [...seen.values()].filter(({ id }) => !recorded.has(id)),
          saved: started,
          notices: [],
        };
      }
      for (const row of seen.values()) {
        if (!replaced.has(row.notice)) continue;
        const observation = { ...row };
        observations.push(observation);
        const members = fresh.get(row.cause) ?? [];
        members.push(observation);
        fresh.set(row.cause, members);
      }
      for (const { retryOf: id, failure } of pending) {
        const outage =
          failure.kind &&
          failure.sourceFailure &&
          (failure.recoveredFrom || failure.type === "source_unreadable")
            ? outages.get(failure.kind)
            : undefined;
        const recovered = failure.recoveredFrom ? outage : undefined;
        const cause = outage?.cause ?? reportCauseKey(failure);
        if (!recovered) present.add(cause);
        if (seen.has(id)) continue;
        const prior = recovered ?? open.get(cause);
        const observation = {
          id,
          cause,
          source: recovered?.source ?? failure.kind ?? "proxy",
          notice: prior?.notice ?? "",
          at: prior && prior.at > at ? prior.at : at,
          failure,
        };
        observations.push(observation);
        if (prior && !replaced.has(prior.notice)) continue;
        const members = fresh.get(cause) ?? [];
        members.push(observation);
        fresh.set(cause, members);
      }
      const cleared = [...open.values()]
        .filter(
          (row) =>
            row.at < at &&
            healthy.has(row.source) &&
            !active.has(row.cause) &&
            !present.has(row.cause) &&
            complete.has(row.notice)
        )
        .map(({ cause }) => cause);
      const closing = new Set(cleared);
      const closures = new Map<string, Occurrence[]>();
      const candidates = new Map(seen);
      for (const row of observations) candidates.set(row.id, row);
      for (const row of candidates.values()) {
        const priorClosure = assignedClosures.get(row.id);
        const closes = priorClosure
          ? replaced.has(priorClosure)
          : row.failure.recoveredFrom &&
            row.cause === outages.get(row.source)?.cause &&
            closing.has(row.cause) &&
            row.notice === open.get(row.cause)?.notice &&
            complete.has(row.notice);
        if (!closes) continue;
        const members = closures.get(row.cause) ?? [];
        members.push(row);
        closures.set(row.cause, members);
      }
      for (const cause of cleared) {
        const outage = open.get(cause);
        if (
          outage?.failure.type === "source_unreadable" &&
          outage.failure.sourceFailure &&
          (!outage.failure.kind || outages.get(outage.source)?.cause === cause) &&
          !closures.has(cause)
        ) {
          closures.set(cause, [outage]);
        }
      }
      const closureIDs = new Set(
        [...closures.values()].flatMap((group) => group.map(({ id }) => id))
      );
      const groups = [...fresh.values(), ...closures.values()];
      const overflow = groups.length > limit;
      const due = overflow
        ? [...groups.slice(0, limit - 1), groups.slice(limit - 1).flat()]
        : groups;
      const additions: Notice[] = [];
      for (const [slot, group] of due.entries()) {
        const key = dispatchCreateKey(
          "r13-notice",
          scope,
          destination,
          at,
          String(slot),
          JSON.stringify(group.map(({ id }) => id))
        );
        const closureMembers: string[] = [];
        const listed = group.map((row) => {
          if (!closureIDs.has(row.id)) {
            row.notice = key;
            return row;
          }
          closureMembers.push(row.id);
          if (row.failure.type !== "source_unreadable") return row;
          return {
            ...row,
            failure: {
              type: "source_recovered",
              kind: row.failure.kind,
              at,
              message: "The source recovered and found no missed events.",
            },
          };
        });
        additions.push(
          planNotice(
            config,
            destination,
            key,
            listed,
            overflow && slot === due.length - 1,
            closureMembers
          )
        );
      }
      if (observations.length || cleared.length || additions.length) {
        await file.writeFile(
          `${JSON.stringify({
            scope,
            at,
            cleared,
            observations,
            notices: additions,
            replaced: [...replaced],
          })}\n`
        );
        await file.sync();
      }
      for (const row of observations) seen.set(row.id, row);
      return {
        observations: [...seen.values()].filter(({ id }) => !recorded.has(id)),
        saved: started,
        notices: additions,
      };
    },
    history
  );
}
