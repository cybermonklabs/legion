import { existsSync } from "node:fs";
import { dispatchCreateKey } from "./commands.ts";
import {
  type ProxyFailure,
  type ReportConfig,
  type ReportProgress,
  reportDeliveryScope,
} from "./failure-report.ts";
import { asObject } from "./json.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";
import type { WakeEntry } from "./wake-state.ts";

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export interface PendingReport {
  retryOf: string;
  omitted: boolean;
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
          saved?.type !== "deferred_failures" ||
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
      const remaining = reports.filter(({ retryOf }) => !claimed.has(retryOf));
      const first = remaining[0];
      if (first) {
        const members = remaining.map(({ retryOf }) => retryOf);
        const batch: FailureBatch = {
          type: "deferred_failures",
          key: dispatchCreateKey("omitted-reports", stream, destination, ...members),
          at: first.failure.at,
          batchMembers: members,
          message: remaining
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

export async function unrecordedReports(
  config: ReportConfig,
  records: readonly WakeEntry[]
): Promise<PendingReport[]> {
  const destination = config.report_to;
  const path = runReportPath();
  if (!destination || !existsSync(path)) return [];
  const scope = reportDeliveryScope(config);
  const recorded = new Set(
    records.filter(({ type }) => type === "report").map(({ delivery_key }) => delivery_key)
  );
  return withRunReport(
    true,
    async (file) => {
      const reports: PendingReport[] = [];
      for (const row of await readReportRows(file)) {
        if (row?.type !== "report" || row.delivery_scope !== scope) continue;
        const deliveryKey = text(row.delivery_key);
        const deliveryBody = text(row.delivery_body);
        const saved = asObject(row.failure);
        const type = text(saved?.type);
        const message = text(saved?.message);
        const at = text(saved?.at);
        if (!deliveryKey || deliveryBody === undefined || !type || message === undefined || !at)
          throw new Error("Invalid owner proxy failure report checkpoint");
        if (recorded.has(deliveryKey)) continue;
        recorded.add(deliveryKey);
        reports.push({
          retryOf: deliveryKey,
          omitted: false,
          failure: {
            type,
            message,
            at,
            key: text(saved?.key),
            kind: text(saved?.kind),
            item: text(saved?.item),
            session: text(saved?.session),
          },
          previous: {
            ownerDelivered: false,
            destination,
            deliveryKey,
            deliveryBody,
            locallyRecorded: true,
            pending: ["owner"],
          },
        });
      }
      return reports;
    },
    path
  );
}
