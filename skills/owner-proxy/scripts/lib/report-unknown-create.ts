import { existsSync } from "node:fs";
import { dispatchCreateKey } from "./commands.ts";
import { DispatchCreateRefused } from "./dispatch-create-outcome.ts";
import { type SavedFailurePost, savedFailurePost, sendFailure } from "./failure-delivery.ts";
import type { ReportConfig } from "./failure-report.ts";
import { reportDeliveryScope } from "./failure-report-journal.ts";
import { reportDeliveryTo } from "./failure-report-plan.ts";
import { asObject } from "./json.ts";
import { reportFilePath } from "./report-destination.ts";
import { reserveWakeReportSlot, stageWakeFailure, wakeReportQueue } from "./report-wake-queue.ts";
import { readReportRows, runReportPath, withRunReport } from "./run-report-file.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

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
  post?: SavedFailurePost;
  receipt?: string;
}

type NoticeOutcome =
  | { type: "unknown_create_notice_deferred"; body: string }
  | { type: "unknown_create_notice_receipt"; receipt: string }
  | { type: "unknown_create_notice_refused"; refusal: string };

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
        if (
          row.type !== "unknown_dispatch_create" ||
          asObject(row.original)?.key !== original.key ||
          typeof row.scope !== "string" ||
          typeof row.key !== "string"
        )
          continue;
        const pinned = savedDestination(config, row.scope);
        if (
          !pinned ||
          row.key !== dispatchCreateKey("unknown-dispatch-create", pinned, original.key)
        ) {
          continue;
        }
        if (typeof row.body !== "string" || !row.body) {
          throw new Error("Invalid Dispatch create uncertainty checkpoint");
        }
        const receipt = rows.find(
          (candidate) =>
            candidate.type === "unknown_create_notice_receipt" &&
            candidate.key === row.key &&
            candidate.scope === row.scope
        )?.receipt;
        const post = await savedFailurePost(pinned, row.key, "comments", {
          followSavedDestination: true,
        });
        const notice = {
          destination: pinned,
          scope: row.scope,
          key: row.key,
          body: row.body,
          post,
        };
        if (typeof receipt === "string" && receipt) return { ...notice, receipt };
        if (post) return notice;
        if (row.scope === scope) pending = notice;
      }
      if (pending) return pending;
      const description = original.committed
        ? `Dispatch committed the create for ${original.target} without a receipt the owner proxy could verify.`
        : `The owner proxy could not confirm a Dispatch create for ${original.target}.`;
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
      return { destination, scope, key, body };
    },
    journal
  );
  if (saved.receipt) return saved.receipt;
  if (
    !saved.post &&
    (await stageWakeFailure(config, {
      type: original.committed ? "dispatch_committed_unattributed" : "dispatch_create_unknown",
      kind: "dispatch",
      key: saved.key,
      item: original.target,
      at: new Date().toISOString(),
      message: saved.body,
    }))
  )
    return false;
  if (saved.post && wakeReportQueue()) {
    await saveNoticeOutcome(journal, saved, {
      type: "unknown_create_notice_deferred",
      body: saved.body,
    });
    return false;
  }
  return sendSavedUnknownNotice(config, journal, saved);
}

async function saveNoticeOutcome(journal: string, saved: SavedNotice, outcome: NoticeOutcome) {
  await withRunReport(
    true,
    async (file) => {
      const rows = await readReportRows(file);
      if (
        rows.some(
          (candidate) =>
            candidate.type === outcome.type &&
            candidate.key === saved.key &&
            candidate.scope === saved.scope
        )
      )
        return;
      await file.writeFile(
        `${JSON.stringify({ scope: saved.scope, key: saved.key, ...outcome })}\n`
      );
      await file.sync();
    },
    journal
  );
}

async function sendSavedUnknownNotice(
  config: ReportConfig,
  journal: string,
  saved: SavedNotice
): Promise<string | false> {
  if (reportFilePath(config.report_to)) return false;
  const delivery = reportDeliveryTo(saved.destination, { key: saved.key, body: saved.body });
  if (!delivery) throw new Error("Invalid Dispatch create uncertainty notice destination");
  const receipt = await sendFailure({ ...delivery, replacementIssue: config.report_to }, () =>
    reserveWakeReportSlot(config)
  );
  await saveNoticeOutcome(journal, saved, { type: "unknown_create_notice_receipt", receipt });
  return receipt;
}

export async function retryDeferredUnknownCreateNotices(config: ReportConfig): Promise<void> {
  const journal = `${runReportPath()}.unknown-creates.jsonl`;
  if (reportFilePath(config.report_to) || !existsSync(journal)) return;
  const rows = await withRunReport(true, readReportRows, journal);
  const settled = new Set(
    rows
      .filter(
        ({ type }) =>
          type === "unknown_create_notice_receipt" || type === "unknown_create_notice_refused"
      )
      .map(({ scope, key }) => JSON.stringify([scope, key]))
  );
  for (const { type, scope, key, body } of rows) {
    if (
      type !== "unknown_create_notice_deferred" ||
      typeof scope !== "string" ||
      typeof key !== "string" ||
      typeof body !== "string" ||
      settled.has(JSON.stringify([scope, key]))
    )
      continue;
    const destination = savedDestination(config, scope);
    if (!destination) continue;
    if (!(await savedFailurePost(destination, key, "comments", { followSavedDestination: true })))
      continue;
    const saved = { destination, scope, key, body };
    try {
      await sendSavedUnknownNotice(config, journal, saved);
    } catch (error) {
      if (error instanceof WakeDeadlineExceeded) throw error;
      if (error instanceof DispatchCreateRefused) {
        await saveNoticeOutcome(journal, saved, {
          type: "unknown_create_notice_refused",
          refusal: error.code,
        });
      } else {
        console.error(`Could not recover deferred Dispatch notice ${key}: ${error}`);
      }
    }
  }
}
