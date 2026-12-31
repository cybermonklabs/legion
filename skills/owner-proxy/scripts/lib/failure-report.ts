import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { proxySession } from "./dispatch-create-attempt.ts";
import { newEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { type Ledger, normalizeLedgerRef, openLedger } from "./ledger.ts";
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
}

export function ownerProxyRole(config: Pick<ProxyConfig, "owner">): string {
  return `owner-proxy-${config.owner.github.toLowerCase()}`;
}

export { proxySession };

export function reportDeliveryScope(config: ReportConfig, issue = config.report_to): string {
  return JSON.stringify([
    config.owner.email.toLowerCase(),
    config.owner.github.toLowerCase(),
    normalizeLedgerRef(config.ledger),
    process.env.DISPATCH_URL ?? "",
    issue,
  ]);
}

function planDelivery(
  config: ReportConfig,
  failure: ProxyFailure,
  issue: string | undefined,
  previous: ReportProgress | undefined
): ReportDelivery | undefined {
  if (!issue || (previous && (previous.ownerDelivered || !previous.pending.includes("owner")))) {
    return undefined;
  }
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const notice =
    failure.key && ["unknown_write", "stale_caught", "pre_send_failure"].includes(failure.type)
      ? { key: failure.key, at: failure.at }
      : undefined;
  const key =
    previous?.deliveryKey ??
    notice?.key ??
    (failure.batchMembers && failure.key
      ? failure.key
      : dispatchCreateKey(
          "failure-report",
          config.owner.email.toLowerCase(),
          issue,
          failure.key ??
            JSON.stringify([
              failure.type,
              failure.at,
              failure.kind,
              failure.item,
              failure.session,
              failure.message,
            ])
        ));
  return {
    channel: "comment",
    issue,
    key,
    body:
      previous?.deliveryBody ??
      `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`,
    ...(notice && { notice }),
  };
}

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
    const receipt = await send(delivery);
    if (receipt === false) return { ...attempt, pending: ["owner"], ownerOmitted: true };
    return {
      ...attempt,
      ownerDelivered: true,
      ownerReceipt: typeof receipt === "string" ? receipt : undefined,
    };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    return { ...attempt, pending: ["owner"], errors: [`Comment delivery failed: ${error}`] };
  }
}

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
  const recorded = attempt.locallyRecorded || attempt.ownerDelivered;
  return {
    type: "report",
    kind: "proxy",
    state: recorded ? "reported" : "delivery_failed",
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
    delivery_omitted: attempt.ownerOmitted,
    ask_id: attempt.askId,
    attempted_key: failure.key,
    delivery_errors: attempt.errors,
    delivery_pending: attempt.pending,
    report_retry_of: retryOf,
    report_batch_members: failure.batchMembers,
  };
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
  return attempt;
}

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const { errors } = await reportUsingLedger(config, failure, undefined, openLedger(config.ledger));
  if (errors.length) throw new Error(errors.join("\n"));
}
