import { newEntry, type ProxyEntry } from "./entry.ts";
import type { Ledger } from "./ledger.ts";
import { appendRunReportOnce } from "./run-report-file.ts";

const failureType = "dispatch_committed_unattributed";

interface MissingAttribution {
  key: string;
  item: string;
  operation: string;
  session: string;
}

export async function recordDispatchCommittedUnattributed(
  ledger: Ledger,
  { key, item, operation, session }: MissingAttribution
): Promise<void> {
  const duplicate = new Error("The missing attribution was already recorded");
  let existing: ProxyEntry | undefined;
  const candidate = newEntry({
    type: "report",
    kind: "proxy",
    state: "committed_unattributed",
    failure_type: failureType,
    failure_key: key,
    failure_item: item,
    write_operation: operation,
    actor: session,
    session,
  });
  let report: ProxyEntry;
  try {
    report = await ledger.append(candidate, {
      validateSnapshot: (records) => {
        existing = records.find(
          (row) =>
            row.type === "report" && row.failure_type === failureType && row.failure_key === key
        );
        if (existing) throw duplicate;
      },
    });
  } catch (error) {
    if (error !== duplicate || !existing) throw error;
    report = existing;
  }
  await appendRunReportOnce({ ...report, type: failureType, key, failure_key: key });
}
