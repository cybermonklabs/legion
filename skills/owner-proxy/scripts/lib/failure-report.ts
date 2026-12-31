import type { ProxyConfig } from "./config.ts";
import { proxySession } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry } from "./entry.ts";
import {
  DispatchCreateCommittedUnattributed,
  DispatchCreateUnknown,
  sendFailure,
} from "./failure-delivery.ts";
import { reportDeliveryScope, reportUnknownDispatchCreate } from "./failure-report-journal.ts";
import { planDelivery } from "./failure-report-plan.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { assertFailureReportDestination, reportDestination } from "./report-destination.ts";
import { appendRunReport, appendRunReportOnce } from "./run-report-file.ts";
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

export type ReportConfig = Pick<
  ProxyConfig, "ledger" | "owner" | "report_to" | "report_project" | "report_inbox_artifact"
>;

export type ReportDelivery = (
  | { channel: "comment"; issue: string }
  | { channel: "ask"; askedOf: string; artifact?: string }
) & {
  key: string;
  body: string;
  notice?: { key: string; at: string };
};

export const reportTargets = ["owner", "session", "role"] as const;
export type ReportTarget = (typeof reportTargets)[number];

export interface ReportProgress {
  ownerDelivered: boolean;
  ownerReceipt?: string;
  ownerUnknown?: boolean;
  refusalCode?: string;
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
}

export function ownerProxyRole(config: Pick<ProxyConfig, "owner">): string {
  return `owner-proxy-${config.owner.github.toLowerCase()}`;
}

export { proxySession };

export function writeFailureCheckpoint(
  config: ReportConfig,
  failure: ProxyFailure,
  destination: string,
  delivery: ReportDelivery | undefined,
  queuedAt?: string
): Promise<void> {
  return appendRunReport(
    {
      type: "report",
      owner: config.owner.github,
      destination,
      failure,
      ...(delivery && {
        delivery_scope: reportDeliveryScope(config, destination),
        delivery_key: delivery.key,
        delivery_body: delivery.body,
        ...(queuedAt && { delivery_queued_at: queuedAt }),
      }),
    },
    { durable: delivery !== undefined }
  );
}

export async function deliverFailure(
  config: ReportConfig,
  failure: ProxyFailure,
  _parent: string | undefined,
  send: (delivery: ReportDelivery) => Promise<unknown>,
  previous?: ReportProgress
): Promise<ReportAttempt> {
  if (config.report_to === "file" && previous?.destination && previous.destination !== "file") {
    return { ...previous, errors: [] };
  }
  const destination = reportDestination(config, previous?.destination);
  const owner = config.owner.github;
  const delivery = planDelivery(config, failure, destination, previous);
  const attempt: ReportAttempt = {
    ownerDelivered: previous?.ownerDelivered ?? false,
    ownerReceipt: previous?.ownerReceipt,
    destination,
    ownerUnknown: previous?.ownerUnknown,
    refusalCode: previous?.refusalCode,
    deliveryKey: delivery?.key ?? previous?.deliveryKey,
    locallyRecorded: previous?.locallyRecorded ?? false,
    askId: previous?.askId,
    pending: [],
    errors: [],
  };
  if (!attempt.locallyRecorded || previous?.destination !== destination) {
    try {
      await writeFailureCheckpoint(config, failure, destination, delivery);
      attempt.locallyRecorded = true;
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      return { ...attempt, pending: ["owner"], errors: [`Local report write failed: ${error}`] };
    }
  }
  if (destination === "file") return attempt;
  try {
    assertFailureReportDestination(destination);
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
    const receipt = await send(delivery);
    if (receipt === false) return { ...attempt, pending: ["owner"], ownerOmitted: true };
    return {
      ...attempt,
      ownerDelivered: true,
      ownerReceipt: typeof receipt === "string" ? receipt : undefined,
      askId: delivery.channel === "ask" && typeof receipt === "string" ? receipt : attempt.askId,
      ownerUnknown: undefined,
    };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    if (error instanceof DispatchCreateRefused) {
      return {
        ...attempt,
        ownerUnknown: undefined,
        refusalCode: error.code,
        errors: [error.message],
      };
    }
    if (error instanceof DispatchCreateUnknown) {
      const target = [destination, failure.item].filter(Boolean).join(" for ");
      const errors = [error.message];
      const committed = error instanceof DispatchCreateCommittedUnattributed;
      try {
        if (committed) {
          await appendRunReportOnce({
            type: "report",
            kind: "proxy",
            state: "committed_unattributed",
            failure_type: "dispatch_committed_unattributed",
            failure_key: delivery.key,
            failure_item: failure.item ?? destination,
            write_operation: delivery.channel === "ask" ? "failure_ask" : "failure_comment",
          });
        }
        await reportUnknownDispatchCreate(config, { key: delivery.key, target, committed, destination });
      } catch (noticeError) {
        if (noticeError instanceof WakeDeadlineExceeded) throw noticeError;
        errors.push(`Could not confirm the separate uncertainty notice: ${noticeError}`);
      }
      return { ...attempt, ownerUnknown: true, pending: ["owner"], errors };
    }
    return { ...attempt, pending: ["owner"], errors: [`Failure report delivery failed: ${error}`] };
  }
}

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
  const recorded = attempt.locallyRecorded || attempt.ownerDelivered;
  return {
    type: "report",
    kind: "proxy",
    state: attempt.ownerDelivered
      ? "reported"
      : attempt.refusalCode
        ? "refused"
        : attempt.ownerUnknown
          ? "unknown"
          : recorded
            ? "reported"
            : "delivery_failed",
    failure_at: failure.at,
    failure_type: failure.type,
    message: attempt.locallyRecorded && !attempt.pending.length ? undefined : failure.message,
    failure_kind: failure.kind,
    failure_item: failure.item,
    failure_session: failure.session,
    failure_key: recorded ? failure.key : undefined,
    owner_delivered: attempt.ownerDelivered,
    owner_receipt: attempt.ownerReceipt,
    delivery_destination: attempt.destination,
    delivery_key: attempt.deliveryKey,
    delivery_route: attempt.locallyRecorded ? "local" : undefined,
    destination_refused: attempt.refusedDestination,
    delivery_refusal_code: attempt.refusalCode,
    delivery_omitted: attempt.ownerOmitted,
    ask_id: attempt.askId,
    attempted_key: failure.key,
    delivery_errors: attempt.errors,
    delivery_pending: attempt.pending,
    report_retry_of: retryOf,
    report_batch_members: failure.batchMembers,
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
  if (!(previous?.ownerUnknown && attempt.ownerUnknown)) {
    const session = proxySession();
    await ledger.append(
      newEntry({ ...reportFields(failure, attempt, retryOf), session, actor: session })
    );
  }
  return attempt;
}

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const { errors } = await reportUsingLedger(config, failure, undefined, openLedger(config.ledger));
  if (errors.length) throw new Error(errors.join("\n"));
}
