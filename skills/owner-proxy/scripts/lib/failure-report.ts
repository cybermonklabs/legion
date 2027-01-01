import type { ProxyConfig } from "./config.ts";
import { proxySession } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { newEntry } from "./entry.ts";
import {
  DispatchCreateCommittedUnattributed,
  DispatchCreateUnknown,
  type FailureReceipt,
  sendFailureWithDestination,
} from "./failure-delivery.ts";
import { planDelivery, replaceFullListLink } from "./failure-report-plan.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import {
  assertFailureReportDestination,
  REPORT_ISSUE,
  reportFilePath,
} from "./report-destination.ts";
import { deliverReportDocument, type ReportDocument } from "./report-document.ts";
import { relocateReportDocument, reportDocumentURL } from "./report-document-markdown.ts";
import { reportDocumentByteLimit } from "./report-notice.ts";
import { reportFields, writeFailureCheckpoint, writeNamedReport } from "./report-records.ts";
import { reportUnknownDispatchCreate } from "./report-unknown-create.ts";
import { reserveWakeReportSlot } from "./report-wake-queue.ts";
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
  recoveredReport?: string;
  recoveredFrom?: "source_unreadable";
  sourceFailure?: string;
}

export type ReportConfig = Pick<
  ProxyConfig,
  | "ledger"
  | "owner"
  | "report_ceiling"
  | "report_notice_items"
  | "report_notice_units"
  | "report_part_items"
> & { report_to?: string };

export interface ReportDelivery {
  channel: "comment";
  issue: string;
  key: string;
  body: string;
  notice?: { key: string; at: string };
  replacementIssue?: string;
  prepareReplacement?(issue: string): Promise<string>;
}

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
  fullList?: string | ReportDocument;
  locallyRecorded?: boolean;
  askId?: string;
  planned?: boolean;
  pending: readonly ReportTarget[];
}

export interface ReportAttempt extends ReportProgress {
  errors: string[];
  refusedDestination?: string;
}

export function ownerProxyRole(config: Pick<ProxyConfig, "owner">): string {
  return `owner-proxy-${config.owner.github.toLowerCase()}`;
}

export { reportFields } from "./report-records.ts";
export { proxySession };

export async function deliverFailure(
  config: ReportConfig,
  failure: ProxyFailure,
  _parent: string | undefined,
  send: (
    delivery: ReportDelivery,
    reserveReplacement?: () => boolean
  ) => Promise<string | FailureReceipt | undefined>,
  previous?: ReportProgress
): Promise<ReportAttempt> {
  const destination = previous?.destination ?? config.report_to;
  const file = reportFilePath(destination);
  if (reportFilePath(config.report_to) && previous?.destination && !file) {
    return { ...previous, errors: [] };
  }
  const owner = config.owner.github;
  const delivery = destination ? planDelivery(config, failure, destination, previous) : undefined;
  const attempt: ReportAttempt = {
    ownerDelivered: previous?.ownerDelivered ?? false,
    ownerReceipt: previous?.ownerReceipt,
    destination,
    ownerUnknown: previous?.ownerUnknown,
    refusalCode: previous?.refusalCode,
    deliveryKey: delivery?.key ?? previous?.deliveryKey,
    locallyRecorded: previous?.locallyRecorded ?? false,
    planned: previous?.planned,
    fullList: previous?.fullList,
    askId: previous?.askId,
    pending: [],
    errors: [],
  };
  if (file || !attempt.locallyRecorded || previous?.destination !== destination) {
    try {
      if (file) {
        const list = typeof previous?.fullList === "string" ? previous.fullList : undefined;
        await writeNamedReport(file, owner, failure, previous?.deliveryKey, list);
      } else {
        await writeFailureCheckpoint(config, failure, destination, delivery);
      }
      attempt.locallyRecorded = true;
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      return { ...attempt, pending: ["owner"], errors: [`Local report write failed: ${error}`] };
    }
  }
  if (file || !destination) return attempt;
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
  const fullList = previous?.fullList;
  if (fullList && typeof fullList !== "string") {
    const problem = await deliverReportDocument(
      config,
      destination,
      fullList,
      delivery.key,
      failure.at
    );
    if (problem) return { ...attempt, ...problem, ownerUnknown: undefined };
  }
  let replacementDocumentProblem: Awaited<ReturnType<typeof deliverReportDocument>>;
  const prepareReplacement =
    fullList && typeof fullList !== "string"
      ? async (issue: string) => {
          if (issue === destination) return delivery.body;
          const relocated = relocateReportDocument(
            fullList,
            destination,
            issue,
            reportDocumentByteLimit()
          );
          const body = replaceFullListLink(
            config,
            delivery,
            reportDocumentURL(destination, fullList.slug),
            reportDocumentURL(issue, relocated.slug)
          );
          replacementDocumentProblem = await deliverReportDocument(
            config,
            issue,
            relocated,
            delivery.key,
            failure.at
          );
          if (replacementDocumentProblem) throw new Error(replacementDocumentProblem.errors[0]);
          return body;
        }
      : undefined;
  try {
    const replacementIssue =
      config.report_to && REPORT_ISSUE.test(config.report_to) ? config.report_to : undefined;
    const receipt = await send(
      {
        ...delivery,
        replacementIssue,
        prepareReplacement,
      },
      () => reserveWakeReportSlot(config)
    );
    return {
      ...attempt,
      ownerDelivered: true,
      ownerReceipt: typeof receipt === "string" ? receipt : receipt?.receipt,
      destination: typeof receipt === "object" ? receipt.destination : destination,
      ownerUnknown: undefined,
    };
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    if (replacementDocumentProblem)
      return { ...attempt, ...replacementDocumentProblem, ownerUnknown: undefined };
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
            write_operation: "failure_comment",
          });
        }
        await reportUnknownDispatchCreate(config, {
          key: delivery.key,
          target,
          committed,
          destination,
        });
      } catch (noticeError) {
        if (noticeError instanceof WakeDeadlineExceeded) throw noticeError;
        errors.push(`Could not confirm the separate uncertainty notice: ${noticeError}`);
      }
      return { ...attempt, ownerUnknown: true, pending: ["owner"], errors };
    }
    return { ...attempt, pending: ["owner"], errors: [`Failure report delivery failed: ${error}`] };
  }
}

export async function reportUsingLedger(
  config: ReportConfig,
  failure: ProxyFailure,
  parent: string | undefined,
  ledger: Ledger,
  previous?: ReportProgress,
  retryOf?: string
): Promise<ReportAttempt> {
  const attempt = await deliverFailure(
    config,
    failure,
    parent,
    sendFailureWithDestination,
    previous
  );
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
