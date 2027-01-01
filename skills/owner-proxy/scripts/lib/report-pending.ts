import { type ReportTarget, reportTargets } from "./failure-report.ts";
import type { PendingReport } from "./failure-report-journal.ts";
import { legacyBudgetOmission, legacyReportIdentity } from "./failure-report-recovery.ts";
import type { WakeEntry } from "./wake-state.ts";

function reportTarget(value: unknown): value is ReportTarget {
  return reportTargets.some((target) => target === value);
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function reportAliases(records: readonly WakeEntry[]): Map<string, string> {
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
