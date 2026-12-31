import { dispatchCreateKey } from "./commands.ts";
import { hasSavedFailurePost, sendFailure } from "./failure-delivery.ts";
import type { ReportConfig } from "./failure-report.ts";
import { reportDeliveryScope } from "./failure-report-journal.ts";
import { reportDeliveryTo } from "./failure-report-plan.ts";
import { asObject } from "./json.ts";
import { reportFilePath } from "./report-destination.ts";
import { stageWakeFailure } from "./report-wake-queue.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";

interface CreateWithoutReceipt {
  key: string;
  target: string;
  committed?: boolean;
  destination?: string;
}

interface SavedNotice {
  destination: string;
  scope: string;
  key: string;
  body: string;
  started: boolean;
  receipt?: string;
}

function savedDestination(config: ReportConfig, scope: string): string | undefined {
  const parts: unknown = JSON.parse(scope);
  const destination = Array.isArray(parts) ? parts[4] : undefined;
  if (typeof destination === "string" && reportDeliveryScope(config, destination) === scope) {
    return destination;
  }
}

export async function reportUnknownDispatchCreate(
  config: ReportConfig,
  original: CreateWithoutReceipt
): Promise<string | false> {
  const destination = original.destination ?? config.report_to;
  if (!destination) return false;
  const journal = `${runReportPath()}.unknown-creates.jsonl`;
  const saved = await withRunReport<SavedNotice>(
    true,
    async (file) => {
      const scope = reportDeliveryScope(config, destination);
      const key = dispatchCreateKey("unknown-dispatch-create", destination, original.key);
      const rows = await readReportRows(file);
      let pending: SavedNotice | undefined;
      for (const row of rows) {
        if (row.type !== "unknown_dispatch_create" || asObject(row.original)?.key !== original.key ||
            typeof row.scope !== "string" || typeof row.key !== "string") continue;
        const pinned = savedDestination(config, row.scope);
        if (!pinned || row.key !== dispatchCreateKey("unknown-dispatch-create", pinned, original.key)) {
          continue;
        }
        if (typeof row.body !== "string" || !row.body) {
          throw new Error("Invalid Dispatch create uncertainty checkpoint");
        }
        const receipt = rows.find((candidate) => candidate.type === "unknown_create_notice_receipt" &&
          candidate.key === row.key && candidate.scope === row.scope)?.receipt;
        const started = await hasSavedFailurePost(pinned, row.key);
        const notice = { destination: pinned, scope: row.scope, key: row.key, body: row.body, started };
        if (typeof receipt === "string" && receipt) return { ...notice, receipt };
        if (started) return notice;
        if (row.scope === scope) pending = notice;
      }
      if (pending) return pending;
      const description = original.committed
        ? `Dispatch committed the create for ${original.target} without a receipt the owner proxy could verify.`
        : `The owner proxy could not confirm a Dispatch create for ${original.target} before its replay window expired.`;
      const body = `${description}\n\nThe proxy will keep checking Dispatch for a receipt for the original request.`;
      await file.writeFile(`${JSON.stringify({
        type: "unknown_dispatch_create", state: "unknown", scope, key, body, original,
      })}\n`);
      await file.sync();
      return { destination, scope, key, body, started: false };
    },
    journal
  );
  if (saved.receipt) return saved.receipt;
  if (!saved.started && await stageWakeFailure(config, {
    type: original.committed ? "dispatch_committed_unattributed" : "dispatch_create_unknown",
    kind: "dispatch",
    key: saved.key,
    item: original.target,
    at: new Date().toISOString(),
    message: saved.body,
  })) return false;
  if (reportFilePath(config.report_to)) return false;
  const delivery = reportDeliveryTo(saved.destination, { key: saved.key, body: saved.body });
  if (!delivery) throw new Error("Invalid Dispatch create uncertainty notice destination");
  const receipt = await sendFailure(delivery);
  await withRunReport(
    true,
    async (file) => {
      const rows = await readReportRows(file);
      if (rows.some((row) => row.type === "unknown_create_notice_receipt" &&
        row.key === saved.key && row.scope === saved.scope)) return;
      await file.writeFile(`${JSON.stringify({
        type: "unknown_create_notice_receipt", scope: saved.scope, key: saved.key, receipt,
      })}\n`);
      await file.sync();
    },
    journal
  );
  return receipt;
}
