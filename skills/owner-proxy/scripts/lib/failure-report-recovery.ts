import { existsSync } from "node:fs";
import { dispatchCreateKey } from "./commands.ts";
import type { ReportConfig } from "./failure-report.ts";
import { type PendingReport, reportDeliveryScope } from "./failure-report-journal.ts";
import { asObject } from "./json.ts";
import { readRunReportRows, runReportPath, withRunReport } from "./run-report-file.ts";
import type { WakeEntry } from "./wake-state.ts";

interface ReportJournalRecovery {
  reports: PendingReport[];
  checkpoints: Map<string, { destination: string; deliveryBody: string }>;
  legacyMessages: Map<string, string>;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function failureIdentity(failure: Record<string, unknown>): string | undefined {
  const { type, at, kind, item, key, session } = failure;
  if (
    typeof type !== "string" ||
    !type ||
    typeof at !== "string" ||
    !Number.isFinite(Date.parse(at)) ||
    (!item && !key) ||
    [kind, item, key, session].some((value) => value !== undefined && typeof value !== "string")
  )
    return undefined;
  return JSON.stringify([type, at, kind, item, key, session]);
}

export function legacyReportIdentity(entry: WakeEntry): string | undefined {
  if (
    entry.attempted_key !== undefined &&
    entry.failure_key !== undefined &&
    entry.attempted_key !== entry.failure_key
  )
    return undefined;
  return failureIdentity({
    type: entry.failure_type,
    at: entry.failure_at,
    kind: entry.failure_kind,
    item: entry.failure_item,
    key: entry.attempted_key ?? entry.failure_key,
    session: entry.failure_session,
  });
}

export function legacyBudgetOmission(entry: WakeEntry): boolean {
  return (
    entry.type === "report" &&
    entry.delivery_omitted === true &&
    entry.owner_delivered === false &&
    Array.isArray(entry.delivery_pending) &&
    entry.delivery_pending.length === 0
  );
}

export async function recoverReportJournal(
  config: ReportConfig,
  records: readonly WakeEntry[]
): Promise<ReportJournalRecovery> {
  const recovery: ReportJournalRecovery = {
    reports: [],
    checkpoints: new Map(),
    legacyMessages: new Map(),
  };
  const destination = config.report_to;
  const path = runReportPath();
  if (!destination || !existsSync(path)) return recovery;
  const scope = reportDeliveryScope(config, destination);
  const recorded = new Set<unknown>();
  for (const { type, delivery_key, report_batch_members, report_occurrence } of records) {
    if (type !== "report") continue;
    recorded.add(delivery_key);
    recorded.add(report_occurrence);
    if (Array.isArray(report_batch_members)) {
      for (const member of report_batch_members) recorded.add(member);
    }
  }
  const legacy = new Map<string, string | null>();
  const rows = await withRunReport(true, readRunReportRows, path);
  const recovered = new Map<string, PendingReport>();
  for (const row of rows) {
    if (row.type !== "report") continue;
    const failure = asObject(row.failure);
    if (
      row.delivery_scope === undefined &&
      row.delivery_key === undefined &&
      row.owner === config.owner.github &&
      row.destination === destination &&
      failure
    ) {
      const identity = failureIdentity(failure);
      if (identity)
        legacy.set(identity, legacy.has(identity) ? null : text(failure.message) || null);
      continue;
    }
    const savedDestination = text(row.destination);
    if (!savedDestination || row.delivery_scope !== reportDeliveryScope(config, savedDestination))
      continue;
    const deliveryKey = text(row.delivery_key);
    const deliveryBody = text(row.delivery_body);
    const type = text(failure?.type);
    const message = text(failure?.message);
    const at = text(failure?.at);
    if (!deliveryKey || deliveryBody === undefined || !type || message === undefined || !at) {
      throw new Error("Invalid owner proxy failure report checkpoint");
    }
    if (
      savedDestination !== destination &&
      typeof row.delivery_queued_at !== "string" &&
      !recorded.has(deliveryKey)
    )
      continue;
    recovery.checkpoints.set(deliveryKey, { destination: savedDestination, deliveryBody });
    if (recorded.has(deliveryKey)) continue;
    recovered.set(deliveryKey, {
      retryOf: deliveryKey,
      queuedAt: text(row.delivery_queued_at),
      failure: {
        type,
        message,
        at,
        key: text(failure?.key),
        kind: text(failure?.kind),
        item: text(failure?.item),
        session: text(failure?.session),
        recoveredReport: text(failure?.recoveredReport),
        recoveredFrom:
          failure?.recoveredFrom === "source_unreadable" ? "source_unreadable" : undefined,
        sourceFailure: text(failure?.sourceFailure),
        batchMembers: Array.isArray(failure?.batchMembers)
          ? failure.batchMembers.filter((id): id is string => typeof id === "string")
          : undefined,
      },
      previous: {
        ownerDelivered: false,
        destination: savedDestination,
        deliveryKey,
        deliveryBody,
        locallyRecorded: true,
        pending: ["owner"],
      },
    });
  }
  for (const [key, report] of recovered) {
    recorded.add(key);
    recovery.reports.push(report);
  }
  for (const row of rows) {
    if (row.type !== "report_row_unreadable") continue;
    const { line, row_hash: hash, at } = row;
    if (
      typeof line !== "number" ||
      !Number.isSafeInteger(line) ||
      line < 1 ||
      typeof hash !== "string" ||
      !/^[0-9a-f]{64}$/.test(hash) ||
      typeof at !== "string" ||
      !Number.isFinite(Date.parse(at))
    )
      continue;
    const deliveryKey = dispatchCreateKey("unreadable-report-row", scope, String(line), hash);
    if (recorded.has(deliveryKey)) continue;
    recorded.add(deliveryKey);
    recovery.reports.push({
      retryOf: deliveryKey,
      failure: {
        type: "report_row_unreadable",
        at,
        key: deliveryKey,
        message: `The owner proxy could not read reports.jsonl line ${line}. The original row is preserved.`,
      },
      previous: { ownerDelivered: false, destination, deliveryKey, pending: ["owner"] },
    });
  }
  for (const entry of records) {
    if (!legacyBudgetOmission(entry)) continue;
    const identity = legacyReportIdentity(entry);
    const message = identity ? legacy.get(identity) : undefined;
    if (message) recovery.legacyMessages.set(entry.id, message);
  }
  return recovery;
}
