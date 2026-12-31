import { captureCommand } from "./commands.ts";
import { recordDispatchCommittedUnattributed } from "./dispatch-committed-unattributed.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { ReportDocumentCreateRefused, sendActNotice } from "./failure-act-delivery.ts";
import {
  type NativeNoticeReceipt,
  type NoticeSource,
  type OwnerNotice,
  parseNoticeSource,
} from "./failure-native-notice.ts";
import { actNotice, hasOwnerNoticeReceipt } from "./failure-notice.ts";
import { withNoticeLock } from "./failure-notice-lock.ts";
import {
  ownerProxyRole,
  type ProxyFailure,
  proxySession,
  type ReportConfig,
  type ReportTarget,
  reportTargets,
} from "./failure-report.ts";
import { stringField } from "./json.ts";
import type { Ledger } from "./ledger.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import { appendActRunReport } from "./run-report-file.ts";

export type ActNoticeDelivery = (
  | { channel: "comment"; issue: string; owner: string; notice: OwnerNotice }
  | {
      channel: "ask";
      project?: string;
      asked_of: string;
      documentReadOnly: boolean;
      notice: OwnerNotice;
    }
  | { channel: "session"; session: string }
  | { channel: "role"; role: string }
) & { body: string };

export interface ActNoticeProgress {
  locallyRecorded?: boolean;
  ownerDelivered: boolean;
  ownerReceipt?: string;
  ownerEventId?: number;
  noticeSource?: NoticeSource;
  refusalCode?: string;
  documentRefusalCode?: string;
  askId?: string;
  pending: readonly ReportTarget[];
}

export interface ActNoticeAttempt extends ActNoticeProgress {
  errors: string[];
}

async function deliverActNotice(
  config: ReportConfig,
  failure: ProxyFailure,
  parent: string | undefined,
  roleHolder: string | undefined,
  send: (delivery: ActNoticeDelivery) => Promise<NativeNoticeReceipt | undefined>,
  previous: ActNoticeProgress,
  notice: OwnerNotice
): Promise<ActNoticeAttempt> {
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const body = `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`;
  const ownerEmail = config.owner.email.trim().toLowerCase();
  const owner: ActNoticeDelivery = config.report_to
    ? {
        channel: "comment",
        issue: config.report_to,
        owner: ownerEmail,
        body,
        notice,
      }
    : {
        channel: "ask",
        project: config.report_project,
        asked_of: ownerEmail,
        documentReadOnly: Boolean(previous.documentRefusalCode),
        body,
        notice,
      };
  async function attempt(target: ReportTarget, delivery: ActNoticeDelivery | undefined) {
    try {
      if (!delivery && target === "session")
        throw new Error("No parent session was found for direct Envoy delivery");
      const value = delivery ? await send(delivery) : undefined;
      if (target === "owner" && !value) throw new Error("No native receipt was returned");
      return { target, value };
    } catch (error) {
      return {
        target,
        error: `${delivery?.channel ?? target} delivery failed: ${String(error)}`,
        documentRefusalCode: error instanceof ReportDocumentCreateRefused ? error.code : undefined,
      };
    }
  }
  const ownerAttempt =
    owner.channel === "ask" && previous.pending.includes("owner")
      ? await attempt("owner", owner)
      : undefined;
  const documentRefusalCode = ownerAttempt?.documentRefusalCode ?? previous.documentRefusalCode;
  const notificationBody = documentRefusalCode
    ? `${body}\n\nThe full report document could not be stored (Dispatch ${documentRefusalCode}).`
    : body;
  const deliveries: Partial<Record<ReportTarget, ActNoticeDelivery>> = {
    owner,
    session: parent ? { channel: "session", session: parent, body: notificationBody } : undefined,
    role:
      config.report_to || !roleHolder || roleHolder === parent
        ? undefined
        : { channel: "role", role: ownerProxyRole(config), body: notificationBody },
  };
  const targets = [...previous.pending];
  if (
    ownerAttempt?.documentRefusalCode &&
    !previous.documentRefusalCode &&
    parent &&
    !targets.includes("session")
  )
    targets.push("session");
  const results = await Promise.all(
    targets.map((target) =>
      target === "owner" && ownerAttempt ? ownerAttempt : attempt(target, deliveries[target])
    )
  );
  const pending: ReportTarget[] = [];
  const errors: string[] = [];
  let { ownerDelivered, ownerReceipt, ownerEventId, askId } = previous;
  for (const result of results) {
    if (result.error !== undefined) {
      pending.push(result.target);
      errors.push(result.error);
    } else if (result.target === "owner") {
      ownerDelivered = true;
      ownerReceipt = result.value?.id;
      ownerEventId = result.value?.eventId;
      if (owner.channel === "ask") askId = ownerReceipt;
    }
  }
  return {
    locallyRecorded: previous.locallyRecorded,
    ownerDelivered,
    ownerReceipt,
    ownerEventId,
    noticeSource: previous.noticeSource,
    documentRefusalCode,
    errors,
    askId,
    pending,
  };
}

function noticeFields(failure: ProxyFailure, attempt: ActNoticeAttempt, retryOf?: string) {
  return {
    type: "report",
    kind: "proxy",
    state: attempt.ownerDelivered
      ? "reported"
      : attempt.pending.length
        ? "delivery_failed"
        : "recorded",
    failure_at: failure.at,
    failure_type: failure.type,
    message: failure.message,
    failure_kind: failure.kind,
    failure_item: failure.item,
    failure_session: failure.session,
    failure_key: attempt.ownerDelivered ? failure.key : undefined,
    owner_delivered: attempt.ownerDelivered,
    locally_recorded: attempt.locallyRecorded,
    delivery_route: attempt.ownerDelivered
      ? attempt.askId
        ? "inbox"
        : "comment"
      : attempt.locallyRecorded
        ? "local"
        : undefined,
    ask_id: attempt.askId,
    owner_receipt: attempt.ownerReceipt,
    owner_event_id: attempt.ownerEventId,
    notice_source: attempt.noticeSource,
    delivery_refusal_code: attempt.noticeSource?.refusalCode ?? attempt.refusalCode,
    report_document_refusal_code: attempt.documentRefusalCode,
    attempted_key: failure.key,
    delivery_errors: attempt.errors,
    delivery_pending: attempt.pending,
    report_retry_of: retryOf,
  };
}

export async function recordActNotice(
  config: ReportConfig,
  observed: ProxyFailure,
  ledger: Ledger,
  localOnly = false
): Promise<ProxyEntry | undefined> {
  const key = observed.key;
  if (!key) throw new Error("An act notice requires its terminal row key");
  return withNoticeLock(key, async () => {
    const find = (rows: readonly ProxyEntry[]) =>
      rows.findLast(
        (row) =>
          row.type === "report" &&
          row.failure_type !== "dispatch_committed_unattributed" &&
          (row.attempted_key === key || row.failure_key === key)
      );
    const records = await ledger.readDays();
    const terminal = records.find((row) => actNotice(row)?.key === key);
    const failure = terminal && actNotice(terminal);
    if (!terminal || !failure?.item)
      throw new Error(`No terminal ledger row owns the notice ${key}`);
    const item = failure.item;
    let latest = find(records);
    const ownerDelivered = hasOwnerNoticeReceipt(latest);
    const priorPending = latest?.delivery_pending;
    const sourceRecord = latest?.notice_source;
    const noticeSource = parseNoticeSource(sourceRecord);
    const refusalCode =
      noticeSource?.refusalCode ?? (stringField(latest, "delivery_refusal_code") || undefined);
    const pending = Array.isArray(priorPending)
      ? reportTargets.filter((target) => priorPending.includes(target))
      : ownerDelivered
        ? []
        : [...reportTargets];
    if (refusalCode) {
      const owner = pending.indexOf("owner");
      if (owner !== -1) pending.splice(owner, 1);
    } else if (!ownerDelivered && !pending.includes("owner")) {
      pending.push("owner");
    }
    if (!pending.length) return;
    const corruptSource = sourceRecord !== undefined && !noticeSource;
    const eventId = latest?.owner_event_id;
    const previous = {
      locallyRecorded: true,
      ownerDelivered,
      ownerReceipt: ownerDelivered ? stringField(latest, "owner_receipt") : undefined,
      ownerEventId: ownerDelivered && typeof eventId === "number" ? eventId : undefined,
      askId: ownerDelivered ? stringField(latest, "ask_id") || undefined : undefined,
      noticeSource,
      refusalCode,
      documentRefusalCode: stringField(latest, "report_document_refusal_code") || undefined,
      pending,
    };
    let retryOf = latest && (stringField(latest, "report_retry_of") || latest.id);
    const session = proxySession();
    const save = async (attempt: ActNoticeAttempt) => {
      const prior = latest?.id;
      latest = await ledger.append(
        newEntry({
          ...noticeFields(failure, attempt, retryOf),
          ...(corruptSource && { notice_source: sourceRecord }),
          session,
          actor: session,
        }),
        {
          validateSnapshot(rows) {
            if (find(rows)?.id !== prior) throw new Error("Another caller recorded this notice");
          },
        }
      );
      retryOf ??= latest.id;
      return latest;
    };
    const origin = !localOnly && isolatedReportOrigin();
    const destination = config.report_to ?? config.report_project;
    await appendActRunReport(key, {
      ...failure,
      ...(destination && { destination }),
      ...(destination && !origin && { destination_refused: destination }),
    });
    if (!origin) {
      if (
        latest?.delivery_route === "local" &&
        Array.isArray(priorPending) &&
        priorPending.includes("owner")
      )
        return;
      return save({ ...previous, errors: [] });
    }
    let source = previous.noticeSource;
    const knownParent = records.findLast(
      ({ kind, type }) => kind === "proxy" && type === "start"
    )?.session;
    const role =
      !config.report_to || !knownParent
        ? await captureCommand(["envoy", "role", ownerProxyRole(config)], { timeoutMs: 30_000 })
        : undefined;
    const roleHolder = role?.code === 0 ? role.stdout.trim() || undefined : undefined;
    const parent = knownParent ?? roleHolder;
    const attempt = await deliverActNotice(
      config,
      failure,
      parent,
      roleHolder,
      async (delivery) => {
        if (corruptSource && (delivery.channel === "comment" || delivery.channel === "ask")) {
          throw new Error("The saved notice sender checkpoint is unreadable");
        }
        try {
          return await sendActNotice(delivery);
        } catch (error) {
          if (error instanceof ReportDocumentCreateRefused) {
            const pending =
              parent && !previous.pending.includes("session")
                ? [...previous.pending, "session" as const]
                : previous.pending;
            await save({ ...previous, pending, documentRefusalCode: error.code, errors: [] });
          }
          throw error;
        }
      },
      previous,
      {
        key,
        at: failure.at,
        source,
        async checkpoint(written) {
          await save({ ...previous, noticeSource: written, errors: [] });
          source = written;
        },
        async unattributed(operation) {
          await recordDispatchCommittedUnattributed(ledger, { key, item, operation, session });
        },
      }
    );
    return save({
      ...attempt,
      noticeSource: source,
      refusalCode,
      pending:
        source?.refusalCode || refusalCode
          ? attempt.pending.filter((target) => target !== "owner")
          : attempt.pending,
    });
  });
}
