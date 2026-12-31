import { dispatchCreateKey } from "./commands.ts";
import { sendFailure } from "./failure-delivery.ts";
import type { ProxyFailure, ReportConfig, ReportProgress } from "./failure-report.ts";
import { reportDeliveryTo } from "./failure-report-plan.ts";
import { asObject } from "./json.ts";
import { normalizeLedgerRef } from "./ledger.ts";
import { reportDestination } from "./report-destination.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export interface PendingReport {
  retryOf: string;
  omitted: boolean;
  queuedAt?: string;
  failure: ProxyFailure;
  previous: ReportProgress;
}

type FailureBatch = ProxyFailure & { key: string; batchMembers: readonly string[] };

export async function planBatches(
  stream: string,
  destination: string,
  reports: readonly PendingReport[]
): Promise<FailureBatch[]> {
  const journal = `${runReportPath()}.failure-batches.jsonl`;
  return withRunReport(
    true,
    async (file) => {
      const wanted = new Set(reports.map(({ retryOf }) => retryOf));
      const claimed = new Set<string>();
      const batches: FailureBatch[] = [];
      for (const row of await readReportRows(file)) {
        if (row?.stream !== stream || row.destination !== destination) continue;
        const saved = asObject(row.failure);
        const members = saved?.batchMembers;
        if (
          (saved?.type !== "deferred_failures" && saved?.type !== "grouped_failures") ||
          typeof saved.key !== "string" ||
          typeof saved.at !== "string" ||
          typeof saved.message !== "string" ||
          !Array.isArray(members) ||
          !members.every((id): id is string => typeof id === "string")
        ) {
          throw new Error("Invalid owner proxy failure report batch");
        }
        if (members.some((id) => wanted.has(id))) {
          batches.push({
            type: saved.type,
            key: saved.key,
            at: saved.at,
            message: saved.message,
            batchMembers: members,
          });
        }
        for (const id of members) claimed.add(id);
      }
      const grouped = new Map<string, PendingReport[]>();
      for (const row of reports) {
        if (claimed.has(row.retryOf) || !row.queuedAt) continue;
        const { type, item, message } = row.failure;
        const reason = item ? message.replaceAll(item, "<item>") : message;
        const cause = JSON.stringify([row.queuedAt, type, reason]);
        const members = grouped.get(cause) ?? [];
        members.push(row);
        grouped.set(cause, members);
      }
      for (const group of grouped.values()) {
        const first = group[0];
        if (!first || group.length < 2) continue;
        const members = group.map(({ retryOf }) => retryOf);
        const batch: FailureBatch = {
          type: "grouped_failures",
          key: dispatchCreateKey("grouped-reports", stream, destination, ...members),
          at: first.failure.at,
          batchMembers: members,
          message: group
            .map(({ failure }) => {
              const location = [failure.kind, failure.item].filter(Boolean).join(" ");
              return `- ${failure.type} at ${failure.at}${location ? ` (${location})` : ""}\n\n${failure.message}`;
            })
            .join("\n\n"),
        };
        await file.writeFile(`${JSON.stringify({ stream, destination, failure: batch })}\n`);
        await file.sync();
        batches.push(batch);
      }
      return batches;
    },
    journal
  );
}

export function reportDeliveryScope(config: ReportConfig, issue = config.report_to): string {
  return JSON.stringify([
    config.owner.email.toLowerCase(),
    config.owner.github.toLowerCase(),
    normalizeLedgerRef(config.ledger),
    process.env.DISPATCH_URL ?? "",
    issue,
  ]);
}

export async function reportUnknownDispatchCreate(
  config: ReportConfig,
  original: { key: string; target: string; committed?: boolean; destination?: string }
): Promise<string | false> {
  const destination = reportDestination(config, original.destination);
  if (destination === "file") return false;
  const scope = reportDeliveryScope(config, destination);
  const key = dispatchCreateKey("unknown-dispatch-create", destination, original.key);
  const journal = `${runReportPath()}.unknown-creates.jsonl`;
  const saved = await withRunReport(
    true,
    async (file) => {
      const rows = (await readReportRows(file)).filter(
        (row) => row?.key === key && row.scope === scope
      );
      const receipt = text(
        rows.find((row) => row?.type === "unknown_create_notice_receipt")?.receipt
      );
      const pending = rows.find((row) => row?.type === "unknown_dispatch_create");
      if (pending) {
        const body = text(pending.body);
        if (!body) throw new Error("Invalid Dispatch create uncertainty checkpoint");
        return { body, receipt };
      }
      const description = original.committed
        ? `Dispatch committed the create for ${original.target} without a receipt the owner proxy could verify.`
        : `The owner proxy could not confirm a Dispatch create for ${original.target} before its replay window expired.`;
      const body = `${description}\n\nThe proxy will keep checking Dispatch for a receipt for the original request.`;
      await file.writeFile(
        `${JSON.stringify({
          type: "unknown_dispatch_create",
          state: "unknown",
          scope,
          key,
          body,
          original,
        })}\n`
      );
      await file.sync();
      return { body, receipt };
    },
    journal
  );
  if (saved.receipt) return saved.receipt;
  const delivery = reportDeliveryTo(destination, { key, body: saved.body });
  if (!delivery) throw new Error("Invalid Dispatch create uncertainty notice destination");
  const receipt = await sendFailure(delivery);
  if (receipt === false) return false;
  await withRunReport(
    true,
    async (file) => {
      const rows = await readReportRows(file);
      if (
        rows.some(
          (row) =>
            row?.type === "unknown_create_notice_receipt" && row.key === key && row.scope === scope
        )
      )
        return;
      await file.writeFile(
        `${JSON.stringify({ type: "unknown_create_notice_receipt", scope, key, receipt })}\n`
      );
      await file.sync();
    },
    journal
  );
  return receipt;
}
