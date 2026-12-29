import { captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { type Ledger, openLedger } from "./ledger.ts";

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
  | { channel: "comment"; issue: string; owner: string }
  | { channel: "ask"; project?: string; document?: string; asked_of: string; at: string }
  | { channel: "session"; session: string }
  | { channel: "role"; role: string }
) & { body: string };

export const reportTargets = ["owner", "session", "role"] as const;
export type ReportTarget = (typeof reportTargets)[number];

export interface ReportProgress {
  ownerDelivered: boolean;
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
  send: (delivery: ReportDelivery) => Promise<string | undefined>,
  previous?: ReportProgress
): Promise<ReportAttempt> {
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const body = `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`;
  const ledger = /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-\d+)?(?:\/|$)/.exec(config.ledger);
  const owner: ReportDelivery = config.report_to
    ? { channel: "comment", issue: config.report_to, owner: config.owner.email, body }
    : {
        channel: "ask",
        project: ledger?.[1] ?? config.report_project,
        document: ledger ? config.ledger : undefined,
        asked_of: config.owner.email,
        at: failure.at,
        body,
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
        return { target, value: delivery ? await send(delivery) : undefined };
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
  let askId = previous?.askId;
  for (const result of results) {
    if (result.error !== undefined) {
      pending.push(result.target);
      errors.push(result.error);
    } else if (result.target === "owner") {
      ownerDelivered = true;
      if (owner.channel === "ask") askId = result.value;
    }
  }
  return { ownerDelivered, errors, askId, pending };
}

export function reportFields(failure: ProxyFailure, attempt: ReportAttempt, retryOf?: string) {
  return {
    type: "report",
    kind: "proxy",
    state: attempt.ownerDelivered ? "reported" : "delivery_failed",
    failure_at: failure.at,
    failure_type: failure.type,
    message: failure.message,
    failure_kind: failure.kind,
    failure_item: failure.item,
    failure_session: failure.session,
    failure_key: attempt.ownerDelivered ? failure.key : undefined,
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
  ledger: Ledger
): Promise<void> {
  const attempt = await deliverFailure(config, failure, parent, sendFailure);
  const { errors } = attempt;
  try {
    const session = proxySession();
    await ledger.append(
      newEntry({ ...reportFields(failure, attempt), at: failure.at, session, actor: session })
    );
  } catch (error) {
    errors.push(`Report ledger append failed: ${String(error)}`);
  }
  if (errors.length) throw new Error(errors.join("\n"));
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
  await reportUsingLedger(config, failure, parent, ledger);
}
