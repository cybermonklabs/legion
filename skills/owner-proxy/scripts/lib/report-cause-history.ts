import { type Notice, noticeOf, type Occurrence, occurrenceOf } from "./report-notice.ts";
import { readReportRows, withRunReport } from "./run-report-file.ts";
import type { WakeEntry } from "./wake-state.ts";

export function readCauseHistory(history: string, scope: string) {
  return withRunReport(
    true,
    async (file) => {
      const open = new Map<string, Occurrence>();
      const seen = new Map<string, Occurrence>();
      const notices = new Map<string, Notice>();
      for (const row of await readReportRows(file, "failure cause journal")) {
        if (row.scope !== scope) continue;
        if (
          !Array.isArray(row.observations) ||
          !Array.isArray(row.notices) ||
          !Array.isArray(row.cleared)
        ) {
          throw new Error("Invalid saved R13 wake plan");
        }
        for (const input of row.observations) {
          const occurrence = occurrenceOf(input);
          open.set(occurrence.cause, occurrence);
          seen.set(occurrence.id, occurrence);
        }
        for (const cause of row.cleared) open.delete(cause);
        if (Array.isArray(row.replaced)) for (const key of row.replaced) notices.delete(key);
        for (const input of row.notices) {
          const notice = noticeOf(input);
          notices.set(notice.key, notice);
        }
      }
      return { open, seen, notices };
    },
    history
  );
}

export function completedCauseNotices(records: readonly WakeEntry[]) {
  return new Set(
    records
      .filter(
        (row) =>
          row.type === "report" &&
          (row.owner_delivered === true ||
            row.delivery_file_written === true ||
            typeof row.delivery_refusal_code === "string")
      )
      .map(({ delivery_key }) => delivery_key)
  );
}
