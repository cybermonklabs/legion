import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { hasSavedFailurePost } from "./failure-delivery.ts";
import { type PendingReport, reportDeliveryScope } from "./failure-report-journal.ts";
import { planDelivery } from "./failure-report-plan.ts";
import { reportFilePath } from "./report-destination.ts";
import {
  type Notice,
  noticeFailure,
  noticeOf,
  type Occurrence,
  occurrenceOf,
  reportCauseKey,
} from "./report-notice.ts";
import { hasNamedReport } from "./report-records.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";
import type { WakeEntry } from "./wake-state.ts";

interface CausePlan {
  observations: Occurrence[];
  notices: Notice[];
}

export async function planCauseNotices(
  config: ProxyConfig,
  pending: readonly PendingReport[],
  records: readonly WakeEntry[],
  at: string,
  healthy: ReadonlySet<string>,
  active: ReadonlySet<string>
): Promise<CausePlan> {
  const scope = reportDeliveryScope(config, "");
  const destination = config.report_to;
  const history = `${runReportPath()}.failure-causes.jsonl`;
  return withRunReport(
    true,
    async (file) => {
      const open = new Map<string, Occurrence>();
      const seen = new Map<string, Occurrence>();
      const notices = new Map<string, Notice>();
      for (const row of await readReportRows(file, "failure cause journal")) {
        if (row.scope !== scope) continue;
        if (
          !Array.isArray(row.observations) ||
          !Array.isArray(row.notices) ||
          !Array.isArray(row.cleared)
        ) {
          throw new Error("Invalid saved R13 wake plan");
        }
        for (const input of row.observations) {
          const occurrence = occurrenceOf(input);
          open.set(occurrence.cause, occurrence);
          seen.set(occurrence.id, occurrence);
        }
        for (const cause of row.cleared) open.delete(cause);
        if (Array.isArray(row.replaced)) for (const key of row.replaced) notices.delete(key);
        for (const input of row.notices) {
          const notice = noticeOf(input);
          notices.set(notice.key, notice);
        }
      }
      const complete = new Set(
        records
          .filter(
            (row) =>
              row.type === "report" &&
              (row.owner_delivered === true ||
                row.delivery_file_written === true ||
                typeof row.delivery_refusal_code === "string")
          )
          .map(({ delivery_key }) => delivery_key)
      );
      const recorded = new Set(records.map(({ report_occurrence }) => report_occurrence));
      const observations: Occurrence[] = [];
      const fresh = new Map<string, Occurrence[]>();
      const present = new Set<string>();
      const replaced = new Set<string>();
      for (const notice of notices.values()) {
        if (complete.has(notice.key)) continue;
        const output = reportFilePath(notice.destination);
        const started = output
          ? await hasNamedReport(output, notice.key)
          : await hasSavedFailurePost(notice.destination, notice.key);
        if (!started) replaced.add(notice.key);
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
        const recovered = failure.recoveredFrom
          ? open.get(reportCauseKey({ ...failure, type: failure.recoveredFrom, item: undefined }))
          : undefined;
        const cause = recovered?.cause ?? reportCauseKey(failure);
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
      const groups = [...fresh.values()];
      const limit = config.report_ceiling ?? 3;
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
          ...group.map(({ id }) => id)
        );
        const failure = { ...noticeFailure(group, overflow && slot === due.length - 1), key };
        const body = reportFilePath(destination)
          ? failure.message
          : planDelivery(config, failure, destination, undefined)?.body;
        if (body === undefined)
          throw new Error("An R13 notice requires an explicit report destination");
        for (const row of group) row.notice = key;
        additions.push({ key, destination, failure, body });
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
        notices: [...notices.values()]
          .filter(({ key }) => !complete.has(key) && !replaced.has(key))
          .concat(additions),
      };
    },
    history
  );
}
