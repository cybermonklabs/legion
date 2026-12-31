import type { ProxyConfig } from "./config.ts";
import { proxySession } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { DispatchPostOmitted } from "./dispatch-visible-write.ts";
import { newEntry } from "./entry.ts";
import {
  DispatchCreateCommittedUnattributed,
  DispatchCreateUnknown,
  hasSavedFailurePost,
  sendFailure,
} from "./failure-delivery.ts";
import { planDelivery, reportDeliveryScope, reportFields } from "./failure-report-plan.ts";
import { stageUnattributedNotice, type UnattributedNotice } from "./failure-report-unattributed.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { assertReportDestination } from "./report-destination.ts";
import { appendRunReport } from "./run-report-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export interface ProxyFailure {
  type: string;
  message: string;
  at: string;
  kind?: string;
  item?: string;
  key?: string;
  session?: string;
  batchMembers?: readonly string[];
}

export type ReportConfig = Pick<ProxyConfig, "ledger" | "owner" | "report_to" | "report_project">;

export interface ReportDelivery {
  channel: "comment";
  issue: string;
  key: string;
  body: string;
  notice?: { key: string; at: string };
}

export const reportTargets = ["owner", "session", "role"] as const;
export type ReportTarget = (typeof reportTargets)[number];

export interface ReportProgress {
  ownerDelivered: boolean;
  ownerReceipt?: string;
  destination?: string;
  deliveryKey?: string;
  deliveryBody?: string;
  locallyRecorded?: boolean;
  askId?: string;
  pending: readonly ReportTarget[];
}

export interface ReportAttempt extends ReportProgress {
  errors: string[];
  refusedDestination?: string;
  ownerOmitted?: boolean;
  receiptUnknown?: true;
  refusal?: string;
  unattributedNotice?: UnattributedNotice;
}

export function ownerProxyRole(config: Pick<ProxyConfig, "owner">): string {
  return `owner-proxy-${config.owner.github.toLowerCase()}`;
}

export { proxySession, reportDeliveryScope, reportFields };

export async function deliverFailure(
  config: ReportConfig,
  failure: ProxyFailure,
  _parent: string | undefined,
  send: (delivery: ReportDelivery) => Promise<unknown>,
  previous?: ReportProgress
): Promise<ReportAttempt> {
  const issue = previous?.destination ?? config.report_to;
  const destination = issue ?? config.report_project;
  const owner = config.owner.github;
  const delivery = planDelivery(config, failure, issue, previous);
  const attempt: ReportAttempt = {
    ownerDelivered: previous?.ownerDelivered ?? false,
    ownerReceipt: previous?.ownerReceipt,
    destination: issue,
    deliveryKey: delivery?.key ?? previous?.deliveryKey,
    locallyRecorded: previous?.locallyRecorded ?? false,
    askId: previous?.askId,
    pending: [],
    errors: [],
  };
  if (!attempt.locallyRecorded) {
    try {
      await appendRunReport(
        {
          type: "report",
          owner,
          destination,
          failure,
          ...(delivery && {
            delivery_scope: reportDeliveryScope(config, delivery.issue),
            delivery_key: delivery.key,
            delivery_body: delivery.body,
          }),
        },
        { durable: delivery !== undefined }
      );
      attempt.locallyRecorded = true;
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      return { ...attempt, pending: ["owner"], errors: [`Local report write failed: ${error}`] };
    }
  }
  if (!destination) return attempt;
  try {
    assertReportDestination({ ...config, report_to: issue });
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      owner,
      destination,
      at: failure.at,
      failure_key: failure.key,
      error: String(error),
    });
    return { ...attempt, refusedDestination: destination, pending: previous?.pending ?? [] };
  }
  if (!delivery) return attempt;
  try {
    const receipt = await send(delivery).catch(async (error: unknown) => {
      if (
        error instanceof DispatchPostOmitted &&
        !(await hasSavedFailurePost(delivery.issue, delivery.key))
      )
        return false;
      throw error;
    });
    if (receipt === false) return { ...attempt, pending: ["owner"], ownerOmitted: true };
    return {
      ...attempt,
      ownerDelivered: true,
      ownerReceipt: typeof receipt === "string" ? receipt : undefined,
    };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const errors = [`Comment delivery failed: ${error}`];
    if (error instanceof DispatchCreateRefused) {
      return { ...attempt, refusal: error.code, errors };
    }
    if (error instanceof DispatchCreateUnknown) {
      const unattributedNotice =
        error instanceof DispatchCreateCommittedUnattributed &&
        failure.type !== "dispatch_committed_unattributed"
          ? await stageUnattributedNotice(config, failure, delivery)
          : undefined;
      return { ...attempt, pending: ["owner"], receiptUnknown: true, unattributedNotice, errors };
    }
    return { ...attempt, pending: ["owner"], errors };
  }
}

export async function stageFailureReport(
  config: ReportConfig,
  failure: ProxyFailure,
  ledger: Ledger
) {
  const delivery = planDelivery(config, failure, config.report_to, undefined);
  if (!delivery) return undefined;
  const previous: ReportProgress = {
    ownerDelivered: false,
    destination: delivery.issue,
    deliveryKey: delivery.key,
    deliveryBody: delivery.body,
    pending: ["owner"],
  };
  const session = proxySession();
  const entry = await ledger.append(
    newEntry({
      ...reportFields(failure, { ...previous, errors: [] }),
      delivery_body: delivery.body,
      actor: session,
      session,
    })
  );
  return { previous, retryOf: entry.id };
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
  const notice = attempt.unattributedNotice;
  if (notice) {
    const records = await ledger.readDays();
    const confirmed = records.some(
      (row) =>
        row.type === "report" &&
        row.delivery_key === notice.retryOf &&
        row.owner_delivered === true &&
        typeof row.owner_receipt === "string" &&
        row.owner_receipt.length > 0
    );
    if (!confirmed) {
      const sent = await deliverFailure(
        config,
        notice.failure,
        parent,
        sendFailure,
        notice.previous
      );
      await ledger.append(
        newEntry({ ...reportFields(notice.failure, sent, notice.retryOf), session, actor: session })
      );
    }
  }
  return attempt;
}

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const { errors } = await reportUsingLedger(config, failure, undefined, openLedger(config.ledger));
  if (errors.length) throw new Error(errors.join("\n"));
}
