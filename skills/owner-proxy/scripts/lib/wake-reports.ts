import {
  type ProxyFailure,
  type ReportProgress,
  type ReportTarget,
  reportFields,
  reportTargets,
} from "./failure-report.ts";
import { type PendingReport, planBatches } from "./failure-report-journal.ts";
import {
  legacyBudgetOmission,
  legacyReportIdentity,
  recoverReportJournal,
} from "./failure-report-recovery.ts";
import { reportDestination } from "./report-destination.ts";
import { queuedWakeReports, queueWakeReport } from "./report-wake-queue.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";
import type { WakeEntry, WakeState } from "./wake-state.ts";

export { beginWakeReports } from "./report-wake-queue.ts";

export async function sendWakeReport(
  state: WakeState,
  failure: ProxyFailure,
  previous?: ReportProgress,
  retryOf?: string
): Promise<void> {
  checkWakeDeadline();
  if (!previous && await queueWakeReport(state, failure).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return false;
  })) return;
  const attempt = await state.runtime.report(failure, previous).catch((error: unknown) => {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return {
      ...previous,
      ownerDelivered: previous?.ownerDelivered ?? false,
      pending: previous?.pending ?? reportTargets,
      errors: [error instanceof Error ? error.message : String(error)],
    };
  });
  if (!(previous?.ownerUnknown && attempt.ownerUnknown)) {
    await state.append(reportFields(failure, attempt, retryOf));
  }
  if (!retryOf || !queuedWakeReports(state)?.has(retryOf)) state.reports.push(failure);
}

function reportTarget(value: unknown): value is ReportTarget {
  return reportTargets.some((target) => target === value);
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function reportAliases(records: readonly WakeEntry[]): Map<string, string> {
  const aliases = new Map<string, string>();
  for (const entry of records) {
    if (entry.type !== "report") continue;
    const key = text(entry.delivery_key);
    if (!key) continue;
    aliases.set(entry.id, key);
    const retryOf = text(entry.report_retry_of);
    if (retryOf) aliases.set(retryOf, key);
  }
  return aliases;
}

export function* pendingReports(
  records: readonly WakeEntry[],
  includeBatched = false,
  legacyMessages: ReadonlyMap<string, string> = new Map()
): Generator<PendingReport> {
  const aliases = reportAliases(records);
  const latest = new Map<
    string,
    {
      entry: WakeEntry;
      retryOf: string;
      receipt?: string;
      unknown?: boolean;
      refusalCode?: string;
    }
  >();
  const batched = new Set<string>();
  const receipted = new Set<string>();
  for (const entry of records) {
    if (entry.type !== "report") continue;
    if (Array.isArray(entry.report_batch_members)) {
      for (const id of entry.report_batch_members) {
        if (typeof id === "string") batched.add(aliases.get(id) ?? id);
      }
    }
    if (!Array.isArray(entry.delivery_pending)) continue;
    const retryOf = text(entry.report_retry_of) ?? entry.id;
    const family = text(entry.delivery_key) ?? aliases.get(retryOf) ?? retryOf;
    const previous = latest.get(family);
    const confirmed = entry.owner_delivered === true ? text(entry.owner_receipt) : undefined;
    if (confirmed) {
      const identity = legacyReportIdentity(entry);
      if (identity) receipted.add(identity);
    }
    latest.set(family, {
      entry,
      retryOf,
      receipt: confirmed || previous?.receipt,
      unknown: entry.state === "unknown" || previous?.unknown,
      refusalCode: text(entry.delivery_refusal_code) || previous?.refusalCode,
    });
  }
  for (const [family, { entry, retryOf, receipt, unknown, refusalCode }] of latest) {
    if (!includeBatched && batched.has(family)) continue;
    const legacy = legacyBudgetOmission(entry);
    const identity = legacy ? legacyReportIdentity(entry) : undefined;
    const ownerDone = Boolean(receipt || refusalCode || (identity && receipted.has(identity)));
    const type = text(entry.failure_type);
    const message =
      text(entry.message) ??
      (legacy
        ? (legacyMessages.get(entry.id) ??
          [
            "The previous wake omitted this report at the Dispatch post limit. Its saved message could not be matched.",
            ...(entry.failure_session
              ? [`Original session: ${text(entry.failure_session) ?? ""}`]
              : []),
          ].join("\n\n"))
        : undefined);
    const pending = (
      legacy ? ["owner" as const] : (entry.delivery_pending as unknown[]).filter(reportTarget)
    ).filter((target) => !ownerDone || target !== "owner");
    if (!type || message === undefined || !pending.length) continue;
    const batchMembers = Array.isArray(entry.report_batch_members)
      ? entry.report_batch_members.filter((id): id is string => typeof id === "string")
      : undefined;
    yield {
      retryOf,
      omitted: !unknown && entry.delivery_omitted === true,
      failure: {
        type,
        message,
        at: text(entry.failure_at) ?? entry.at,
        kind: text(entry.failure_kind),
        item: text(entry.failure_item),
        key: text(entry.attempted_key),
        session: text(entry.failure_session),
        batchMembers,
      },
      previous: {
        ownerDelivered:
          receipt !== undefined ||
          (typeof entry.owner_delivered === "boolean"
            ? entry.owner_delivered
            : entry.state === "reported"),
        ownerReceipt: receipt ?? text(entry.owner_receipt),
        ownerUnknown: !ownerDone && unknown,
        refusalCode: receipt ? undefined : refusalCode,
        destination: text(entry.delivery_destination),
        deliveryKey: text(entry.delivery_key) ?? aliases.get(retryOf),
        locallyRecorded: entry.delivery_route === "local",
        askId: text(entry.ask_id),
        pending,
      },
    };
  }
}

async function deliverWakeReports(state: WakeState, reports: readonly PendingReport[]): Promise<void> {
  const config = state.runtime.config;
  const stream = JSON.stringify([config?.ledger ?? "", process.env.DISPATCH_URL ?? ""]);
  const groups = new Map<string, PendingReport[]>();
  for (const row of reports) {
    if ((!row.queuedAt && !row.omitted) || row.failure.batchMembers) continue;
    const destination = row.previous.destination ?? (config ? reportDestination(config) : undefined);
    if (!destination || !row.previous.pending.includes("owner")) continue;
    const group = groups.get(destination) ?? [];
    group.push(row);
    groups.set(destination, group);
  }
  const planned = new Map<string, PendingReport>();
  for (const [destination, group] of groups) {
    for (const batch of await planBatches(stream, destination, group)) {
      const previous = {
        ownerDelivered: false,
        destination,
        deliveryKey: batch.key,
        pending: ["owner"] as const,
      };
      const row = { failure: batch, previous, retryOf: batch.key, omitted: false };
      for (const member of batch.batchMembers) planned.set(member, row);
    }
  }
  const sent = new Set<string>();
  for (const candidate of reports) {
    const row = planned.get(candidate.retryOf) ?? candidate;
    if (sent.has(row.retryOf)) continue;
    sent.add(row.retryOf);
    if (row !== candidate) {
      await state.append(reportFields(row.failure, { ...row.previous, errors: [] }, row.retryOf));
    }
    await sendWakeReport(state, row.failure, row.previous, row.retryOf);
  }
}

export async function flushWakeReports(state: WakeState): Promise<void> {
  const queue = queuedWakeReports(state);
  if (queue?.size) await deliverWakeReports(state, [...queue.values()]);
}

export async function retryWakeReports(
  state: WakeState,
  include: (failure: ProxyFailure) => boolean = () => true
): Promise<void> {
  const config = state.runtime.config;
  if (config?.report_to === "file") return;
  const recovery = config ? await recoverReportJournal(config, state.records) : undefined;
  const aliases = reportAliases(state.records);
  const recorded = new Set(aliases.values());
  const queued = queuedWakeReports(state);
  const reports = [
    ...[...pendingReports(state.records, false, recovery?.legacyMessages)].map((row) => {
      const checkpoint = row.previous.deliveryKey
        ? recovery?.checkpoints.get(row.previous.deliveryKey)
        : undefined;
      return checkpoint ? { ...row, previous: { ...row.previous, ...checkpoint } } : row;
    }),
    ...(recovery?.reports ?? []).filter(
      ({ retryOf, previous }) => !queued?.has(retryOf) &&
        (!previous.deliveryKey || !recorded.has(previous.deliveryKey))
    ),
  ];
  const original = new Map(
    [...pendingReports(state.records, true, recovery?.legacyMessages)].map((row) => [
      aliases.get(row.retryOf) ?? row.retryOf,
      row.failure,
    ])
  );
  const allowed = reports.filter(({ failure }) =>
    include(failure) ||
    failure.batchMembers?.some((id) => {
      const member = original.get(aliases.get(id) ?? id);
      return member !== undefined && include(member);
    })
  );
  await deliverWakeReports(state, allowed);
}
