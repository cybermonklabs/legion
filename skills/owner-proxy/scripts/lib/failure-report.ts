import type { ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { assertReportDestination } from "./report-destination.ts";
import { appendRunReport } from "./run-report-file.ts";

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

export interface ReportDelivery {
  channel: "comment";
  issue: string;
  body: string;
}

export const reportTargets = ["owner", "session", "role"] as const;
export type ReportTarget = (typeof reportTargets)[number];

export interface ReportProgress {
  ownerDelivered: boolean;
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
  _parent: string | undefined,
  send: (delivery: ReportDelivery) => Promise<unknown>,
  previous?: ReportProgress
): Promise<ReportAttempt> {
  const destination = config.report_to ?? config.report_project;
  const owner = config.owner.github;
  const attempt: ReportAttempt = {
    ownerDelivered: previous?.ownerDelivered ?? false,
    locallyRecorded: previous?.locallyRecorded ?? false,
    askId: previous?.askId,
    pending: [],
    errors: [],
  };
  if (!attempt.locallyRecorded) {
    try {
      await appendRunReport({ type: "report", owner, destination, failure });
      attempt.locallyRecorded = true;
    } catch (error) {
      return { ...attempt, pending: ["owner"], errors: [`Local report write failed: ${error}`] };
    }
  }
  if (!destination) return attempt;
  try {
    assertReportDestination(config);
  } catch (error) {
    await appendRunReport({
      type: "destination_refused",
      owner,
      destination,
      at: failure.at,
      failure_key: failure.key,
      error: String(error),
    });
    return { ...attempt, refusedDestination: destination };
  }
  if (
    !config.report_to ||
    attempt.ownerDelivered ||
    (previous && !previous.pending.includes("owner"))
  )
    return attempt;

  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const delivery: ReportDelivery = {
    channel: "comment",
    issue: config.report_to,
    body: `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`,
  };
  try {
    const posted = (await send(delivery)) !== false;
    return { ...attempt, ownerDelivered: posted, ownerOmitted: !posted };
  } catch (error) {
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
    delivery_route: attempt.locallyRecorded ? "local" : undefined,
    destination_refused: attempt.refusedDestination,
    delivery_omitted: attempt.ownerOmitted,
    ask_id: attempt.askId,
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

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const { errors } = await reportUsingLedger(config, failure, undefined, openLedger(config.ledger));
  if (errors.length) throw new Error(errors.join("\n"));
}
