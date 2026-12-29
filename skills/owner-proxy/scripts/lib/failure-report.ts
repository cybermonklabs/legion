import { captureCommand } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import { newEntry } from "./entry.ts";
import { sendFailure } from "./failure-delivery.ts";
import { type Ledger, openLedger } from "./ledger.ts";
import { lifecycleState } from "./lifecycle-state.ts";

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
  send: (delivery: ReportDelivery) => Promise<string | undefined>
) {
  const location = [failure.kind, failure.item].filter(Boolean).join(" ");
  const body = `Owner proxy reported ${failure.type} at ${failure.at}.\n\n${failure.message}${location ? `\n\n${location}` : ""}`;
  const ledger = /^dispatch:\/\/([A-Z][A-Z0-9]*)(?:-\d+)?(?:\/|$)/.exec(config.ledger);
  const deliveries: ReportDelivery[] = config.report_to
    ? [{ channel: "comment", issue: config.report_to, owner: config.owner.email, body }]
    : [
        {
          channel: "ask",
          project: ledger?.[1] ?? config.report_project,
          document: ledger ? config.ledger : undefined,
          asked_of: config.owner.email,
          at: failure.at,
          body,
        },
      ];
  if (parent) deliveries.push({ channel: "session", session: parent, body });
  if (!config.report_to) deliveries.push({ channel: "role", role: ownerProxyRole(config), body });
  const results = await Promise.allSettled(deliveries.map(async (delivery) => send(delivery)));
  const errors = results.flatMap((result, index) =>
    result.status === "rejected"
      ? [`${deliveries[index]?.channel} delivery failed: ${String(result.reason)}`]
      : []
  );
  if (!parent) errors.push("No parent session was found for direct Envoy delivery");
  const owner = results[0];
  const askId = !config.report_to && owner?.status === "fulfilled" ? owner.value : undefined;
  return { ownerDelivered: owner?.status === "fulfilled", errors, askId };
}

export async function reportUsingLedger(
  config: ReportConfig,
  failure: ProxyFailure,
  parent: string | undefined,
  ledger: Ledger
): Promise<void> {
  const { ownerDelivered, errors, askId } = await deliverFailure(
    config,
    failure,
    parent,
    sendFailure
  );
  try {
    const session = proxySession();
    await ledger.append(
      newEntry({
        type: "report",
        kind: "proxy",
        at: failure.at,
        session,
        actor: session,
        state: ownerDelivered ? "reported" : "delivery_failed",
        failure_type: failure.type,
        message: failure.message,
        failure_kind: failure.kind,
        failure_item: failure.item,
        failure_session: failure.session,
        failure_key: ownerDelivered ? failure.key : undefined,
        ask_id: askId,
        attempted_key: failure.key,
        delivery_errors: errors,
      })
    );
  } catch (error) {
    errors.push(`Report ledger append failed: ${String(error)}`);
  }
  if (errors.length) throw new Error(errors.join("\n"));
}

export async function report(config: ProxyConfig, failure: ProxyFailure): Promise<void> {
  const ledger = openLedger(config.ledger);
  let parent: string | undefined;
  try {
    parent = lifecycleState(await ledger.readDays()).start?.session;
  } catch {
    parent = undefined;
  }
  if (!parent) {
    const found = await captureCommand(["envoy", "role", ownerProxyRole(config)], {
      timeoutMs: 30_000,
    });
    if (found.code === 0) parent = found.stdout.trim() || undefined;
  }
  await reportUsingLedger(config, failure, parent, ledger);
}
