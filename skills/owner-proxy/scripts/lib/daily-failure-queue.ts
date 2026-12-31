import { appendRunReportOnce } from "./daily-run-report-file.ts";
import { newEntry } from "./entry.ts";
import { type ProxyFailure, reportFields } from "./failure-report.ts";
import type { Ledger } from "./ledger.ts";

export interface DailyFailure {
  key: string;
  type: string;
  message: string;
  item?: string;
  operation?: string;
  state?: "committed_unattributed" | "unknown";
  day?: string;
}

export async function queueDailyFailure(
  ledger: Ledger,
  session: string,
  now: Date,
  { key, type, message, item, operation, state, day }: DailyFailure
) {
  const history = (await ledger.readDays()).filter(
    (row) => row.type === "report" && (row.failure_key === key || row.attempted_key === key)
  );
  if (history.some((row) => Array.isArray(row.delivery_pending))) return;
  const failure: ProxyFailure = { key, type, message, item, session, at: now.toISOString() };
  const prior = history.at(-1);
  const fields = reportFields(
    failure,
    { ownerDelivered: false, locallyRecorded: true, pending: ["owner"], errors: [] },
    prior?.id
  );
  const entry = newEntry({
    ...fields,
    state: prior ? "delivery_pending" : (state ?? "delivery_pending"),
    day,
    write_operation: operation,
    owner_delivery_required: true,
    at: failure.at,
    session,
    actor: `agent:${session}`,
  });
  await appendRunReportOnce({ ...(prior ?? entry), failure_key: key });
  await ledger.append(entry, { ifRunning: true });
}
