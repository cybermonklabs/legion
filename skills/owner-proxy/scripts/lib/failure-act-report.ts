import { captureCommand } from "./commands.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { sendActNotice } from "./failure-act-delivery.ts";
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
  | { channel: "comment"; issue: string; owner: string; notice?: OwnerNotice }
  | {
      channel: "ask";
      project?: string;
      document?: string;
      asked_of: string;
      at: string;
      notice?: OwnerNotice;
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
  send: (delivery: ActNoticeDelivery) => Promise<string | NativeNoticeReceipt | undefined>,
  previous?: ActNoticeProgress,
  notice?: OwnerNotice
): Promise<ActNoticeAttempt> {
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const body = `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`;
  const ledger = /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-\d+)?(?:\/|$)/.exec(config.ledger);
  const ownerEmail = config.owner.email.trim().toLowerCase();
  const owner: ActNoticeDelivery = config.report_to
    ? {
        channel: "comment",
        issue: config.report_to,
        owner: ownerEmail,
        body,
        ...(notice && { notice }),
      }
    : {
        channel: "ask",
        project: ledger?.[1] ?? config.report_project,
        document: ledger ? config.ledger : undefined,
        asked_of: ownerEmail,
        at: failure.at,
        body,
        ...(notice && { notice }),
      };
  const deliveries: Partial<Record<ReportTarget, ActNoticeDelivery>> = {
    owner,
    session: parent ? { channel: "session", session: parent, body } : undefined,
    role:
      config.report_to || !roleHolder || roleHolder === parent
        ? undefined
        : { channel: "role", role: ownerProxyRole(config), body },
  };
  const targets = previous?.pending ?? reportTargets;
  const results = await Promise.all(
    targets.map(async (target) => {
      const delivery = deliveries[target];
      try {
        if (!delivery && target === "session")
          throw new Error("No parent session was found for direct Envoy delivery");
        const value = delivery ? await send(delivery) : undefined;
        if (target === "owner" && notice && !value)
          throw new Error("No native receipt was returned");
        return { target, value };
      } catch (error) {
        return {
          target,
          error: `${delivery?.channel ?? target} delivery failed: ${String(error)}`,
        };
      }
    })
  );
  const pending: ReportTarget[] = [];
  const errors: string[] = [];
  let ownerDelivered = previous?.ownerDelivered ?? false;
  let ownerReceipt = previous?.ownerReceipt;
  let ownerEventId = previous?.ownerEventId;
  let askId = previous?.askId;
  for (const result of results) {
    if (result.error !== undefined) {
      pending.push(result.target);
      errors.push(result.error);
    } else if (result.target === "owner") {
      ownerDelivered = true;
      ownerReceipt = typeof result.value === "string" ? result.value : result.value?.id;
      ownerEventId = typeof result.value === "object" ? result.value.eventId : undefined;
      if (owner.channel === "ask") askId = ownerReceipt;
    }
  }
  return {
    locallyRecorded: previous?.locallyRecorded,
    ownerDelivered,
    ownerReceipt,
    ownerEventId,
    noticeSource: previous?.noticeSource,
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
        (row) => row.type === "report" && (row.attempted_key === key || row.failure_key === key)
      );
    const records = await ledger.readDays();
    const failure = records.map(actNotice).find((notice) => notice?.key === key);
    if (!failure) throw new Error(`No terminal ledger row owns the notice ${key}`);
    let latest = find(records);
    const ownerDelivered = hasOwnerNoticeReceipt(latest);
    const priorPending = latest?.delivery_pending;
    const pending = Array.isArray(priorPending)
      ? reportTargets.filter((target) => priorPending.includes(target))
      : ownerDelivered
        ? []
        : [...reportTargets];
    if (ownerDelivered && !pending.length) return;
    if (!ownerDelivered && !pending.includes("owner")) pending.push("owner");
    const sourceRecord = latest?.notice_source;
    const noticeSource = parseNoticeSource(sourceRecord);
    const corruptSource = sourceRecord !== undefined && !noticeSource;
    const eventId = latest?.owner_event_id;
    const previous = {
      locallyRecorded: true,
      ownerDelivered,
      ownerReceipt: ownerDelivered ? stringField(latest, "owner_receipt") : undefined,
      ownerEventId: ownerDelivered && typeof eventId === "number" ? eventId : undefined,
      askId: ownerDelivered ? stringField(latest, "ask_id") || undefined : undefined,
      noticeSource,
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
        return sendActNotice(delivery);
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
      }
    );
    return save({ ...attempt, noticeSource: source });
  });
}
