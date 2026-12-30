import { captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import {
  type NativeNoticeReceipt,
  type NoticeSource,
  type OwnerNotice,
  parseNoticeSource,
} from "./failure-native-notice.ts";
import { actNotice } from "./failure-notice.ts";
import { withNoticeLock } from "./failure-notice-lock.ts";
import { stringField } from "./json.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { isolatedReportOrigin } from "./report-destination.ts";
import { appendActRunReport } from "./run-report-file.ts";

export interface ProxyFailure {
  type: string;
  message: string;
  at: string;
  kind?: string;
  item?: string;
  key?: string;
  session?: string;
}

export type ReportConfig = Pick<ProxyConfig, "ledger" | "owner" | "report_to" | "report_project">;

export type ReportDelivery = (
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

export const reportTargets = ["owner", "session", "role"] as const;
export type ReportTarget = (typeof reportTargets)[number];

export interface ReportProgress {
  locallyRecorded?: boolean;
  ownerDelivered: boolean;
  ownerReceipt?: string;
  ownerEventId?: number;
  noticeSource?: NoticeSource;
  askId?: string;
  pending: readonly ReportTarget[];
}

export interface ReportAttempt extends ReportProgress {
  errors: string[];
}

export function ownerProxyRole(config: Pick<ProxyConfig, "owner">): string {
  return `owner-proxy-${config.owner.github.toLowerCase()}`;
}

export function proxySession(): string {
  const id =
    process.env.OMP_SESSION_ID ||
    process.env.ENVOY_SESSION_ID ||
    process.env.CLAUDE_CODE_SESSION_ID;
  if (!id) throw new Error("The owner proxy requires an agent session ID");
  return id;
}

export async function deliverFailure(
  config: ReportConfig,
  failure: ProxyFailure,
  parent: string | undefined,
  send: (delivery: ReportDelivery) => Promise<string | NativeNoticeReceipt | undefined>,
  previous?: ReportProgress,
  notice?: OwnerNotice
): Promise<ReportAttempt> {
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const body = `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`;
  const ledger = /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-\d+)?(?:\/|$)/.exec(config.ledger);
  const ownerEmail = config.owner.email.trim().toLowerCase();
  const owner: ReportDelivery = config.report_to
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
  const deliveries: Partial<Record<ReportTarget, ReportDelivery>> = {
    owner,
    session: parent ? { channel: "session", session: parent, body } : undefined,
    role: config.report_to ? undefined : { channel: "role", role: ownerProxyRole(config), body },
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

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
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

export async function reportUsingLedger(
  config: ReportConfig,
  failure: ProxyFailure,
  parent: string | undefined,
  ledger: Ledger,
  previous?: ReportProgress,
  retryOf?: string
): Promise<ReportAttempt> {
  const attempt = await deliverFailure(config, failure, parent, sendFailure, previous);
  const session = proxySession();
  await ledger.append(
    newEntry({ ...reportFields(failure, attempt, retryOf), session, actor: session })
  );
  return attempt;
}

export async function recordActNotice(
  config: ReportConfig,
  observed: ProxyFailure,
  ledger: Ledger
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
    const ownerDelivered =
      typeof latest?.owner_delivered === "boolean"
        ? latest.owner_delivered
        : latest?.state === "reported";
    const priorPending = latest?.delivery_pending;
    const pending = Array.isArray(priorPending)
      ? reportTargets.filter((target) => priorPending.includes(target))
      : ownerDelivered
        ? []
        : [...reportTargets];
    if ((ownerDelivered || latest?.locally_recorded === true) && !pending.length) return;
    if (!ownerDelivered && !pending.includes("owner")) pending.push("owner");
    const sourceRecord = latest?.notice_source;
    const noticeSource = parseNoticeSource(sourceRecord);
    const corruptSource = sourceRecord !== undefined && !noticeSource;
    const eventId = latest?.owner_event_id;
    const previous = {
      locallyRecorded: true,
      ownerDelivered,
      ownerReceipt: stringField(latest, "owner_receipt") || undefined,
      ownerEventId: typeof eventId === "number" ? eventId : undefined,
      askId: stringField(latest, "ask_id") || undefined,
      noticeSource,
      pending,
    };
    let retryOf = latest && (stringField(latest, "report_retry_of") || latest.id);
    const session = proxySession();
    const save = async (attempt: ReportAttempt) => {
      const prior = latest?.id;
      latest = await ledger.append(
        newEntry({
          ...reportFields(failure, attempt, retryOf),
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
    const origin = isolatedReportOrigin();
    const destination = config.report_to ?? config.report_project;
    await appendActRunReport(key, {
      ...failure,
      ...(destination && { destination }),
      ...(destination && !origin && { destination_refused: destination }),
    });
    if (!origin) {
      if (latest?.locally_recorded === true) return;
      return save({ ...previous, pending: latest ? pending : [], errors: [] });
    }
    let source = previous.noticeSource;
    const parent =
      records.findLast(({ kind, type }) => kind === "proxy" && type === "start")?.session ??
      (await reportParent(config, ledger));
    const attempt = await deliverFailure(
      config,
      failure,
      parent,
      async (delivery) => {
        if (corruptSource && (delivery.channel === "comment" || delivery.channel === "ask")) {
          throw new Error("The saved notice sender checkpoint is unreadable");
        }
        return sendFailure(delivery);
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

export async function reportParent(
  config: ReportConfig,
  ledger: Ledger
): Promise<string | undefined> {
  let parent: string | undefined;
  try {
    parent = (await ledger.readDays()).findLast(
      ({ kind, type }) => kind === "proxy" && type === "start"
    )?.session;
  } catch {
    parent = undefined;
  }
  if (!parent) {
    const found = await captureCommand(["envoy", "role", ownerProxyRole(config)], {
      timeoutMs: 30_000,
    });
    if (found.code === 0) parent = found.stdout.trim() || undefined;
  }
  return parent;
}

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const ledger = openLedger(config.ledger);
  const parent = await reportParent(config, ledger);
  const { errors } = await reportUsingLedger(config, failure, parent, ledger);
  if (errors.length) throw new Error(errors.join("\n"));
}
